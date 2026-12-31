package reader

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

type UserRole string

const (
	RoleAdmin  UserRole = "admin"
	RoleMember UserRole = "member"
)

func ParseUserRole(raw string) (UserRole, error) {
	switch UserRole(raw) {
	case RoleAdmin, RoleMember:
		return UserRole(raw), nil
	default:
		return "", fmt.Errorf("invalid user role: %q", raw)
	}
}

type User struct {
	ID         int64    `json:"id"`
	Username   string   `json:"username"`
	Role       UserRole `json:"role"`
	DBFilename string   `json:"db_filename"`
	CreatedAt  string   `json:"created_at"`
}

const (
	sessionCookieName = "calm_session"
	sessionDuration   = 30 * 24 * time.Hour
)

var validUsernameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,31}$`)

const systemSchemaSQL = `
CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'member',
    db_filename TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    token_hash TEXT PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS api_tokens (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT 'read',
    token_hash TEXT NOT NULL UNIQUE,
    last_used_at TEXT,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_api_tokens_user ON api_tokens(user_id);
`

// SystemDB stores user accounts and login sessions in data/system.db.
type SystemDB struct {
	analytics                    *analyticsDB
	sql                          *sql.DB
	retentionOnce                sync.Once
	retentionStop, retentionDone chan struct{}
}

func OpenSystemDB(path string) (*SystemDB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	for _, p := range []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA busy_timeout = 10000",
	} {
		if _, err := conn.Exec(p); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	if _, err := conn.Exec(systemSchemaSQL); err != nil {
		_ = conn.Close()
		return nil, err
	}
	analytics, err := openAnalytics(path, conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("open analytics: %w", err)
	}
	return &SystemDB{sql: conn, analytics: analytics}, nil
}

func (s *SystemDB) Close() error {
	if s.retentionStop != nil {
		close(s.retentionStop)
		<-s.retentionDone
		s.retentionStop = nil
	}
	return errors.Join(s.analytics.close(), s.sql.Close())
}

func (s *SystemDB) UserCount() (int, error) {
	var n int
	err := s.sql.QueryRow("SELECT COUNT(*) FROM users").Scan(&n)
	return n, err
}

func (s *SystemDB) CreateUser(username, password string, role UserRole) (User, error) {
	uname := strings.ToLower(strings.TrimSpace(username))
	if !validUsernameRe.MatchString(uname) {
		return User{}, fmt.Errorf("username must be 2-32 lowercase letters, digits, '-' or '_'")
	}
	if len(password) < 4 {
		return User{}, fmt.Errorf("password must be at least 4 characters")
	}
	if _, err := ParseUserRole(string(role)); err != nil {
		return User{}, err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	// Removing an account leaves its portable DB behind. A reused username
	// must not inherit the former reader's history or sharing consent.
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return User{}, err
	}
	dbFile := fmt.Sprintf("%s-%x.db", uname, suffix)
	now := UTCNowISO()

	res, err := s.sql.Exec(
		"INSERT INTO users (username, password_hash, role, db_filename, created_at) VALUES (?, ?, ?, ?, ?)",
		uname, string(hash), string(role), dbFile, now,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return User{}, fmt.Errorf("user %q already exists", uname)
		}
		return User{}, err
	}
	id, _ := res.LastInsertId()
	return User{ID: id, Username: uname, Role: role, DBFilename: dbFile, CreatedAt: now}, nil
}

func (s *SystemDB) Authenticate(username, password string) (*User, error) {
	uname := strings.ToLower(strings.TrimSpace(username))
	var u User
	var roleStr, hash string
	err := s.sql.QueryRow(
		"SELECT id, username, password_hash, role, db_filename, created_at FROM users WHERE username = ?",
		uname,
	).Scan(&u.ID, &u.Username, &hash, &roleStr, &u.DBFilename, &u.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("invalid username or password")
	}
	if err != nil {
		return nil, err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return nil, fmt.Errorf("invalid username or password")
	}
	u.Role = UserRole(roleStr)
	return &u, nil
}

func (s *SystemDB) ListUsers() ([]User, error) {
	rows, err := s.sql.Query("SELECT id, username, role, db_filename, created_at FROM users ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		var roleStr string
		if err := rows.Scan(&u.ID, &u.Username, &roleStr, &u.DBFilename, &u.CreatedAt); err != nil {
			return nil, err
		}
		u.Role = UserRole(roleStr)
		out = append(out, u)
	}
	return out, nil
}

func (s *SystemDB) GetUser(id int64) (*User, error) {
	var u User
	var roleStr string
	err := s.sql.QueryRow(
		"SELECT id, username, role, db_filename, created_at FROM users WHERE id = ?", id,
	).Scan(&u.ID, &u.Username, &roleStr, &u.DBFilename, &u.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.Role = UserRole(roleStr)
	return &u, nil
}

func (s *SystemDB) DeleteUser(id int64) (bool, error) {
	res, err := s.sql.Exec("DELETE FROM users WHERE id = ?", id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *SystemDB) ResetUserPassword(id int64, newPassword string) error {
	if len(newPassword) < 4 {
		return fmt.Errorf("password must be at least 4 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	res, err := s.sql.Exec("UPDATE users SET password_hash = ? WHERE id = ?", string(hash), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("user not found")
	}
	// Revoke existing sessions for that user so the new password takes effect immediately
	_, _ = s.sql.Exec("DELETE FROM sessions WHERE user_id = ?", id)
	return nil
}

func (s *SystemDB) CreateSession(userID int64) (rawToken string, expiresAt time.Time, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", time.Time{}, err
	}
	rawToken = hex.EncodeToString(buf)
	expiresAt = time.Now().UTC().Add(sessionDuration)
	_, err = s.sql.Exec(
		"INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)",
		hashToken(rawToken), userID, expiresAt.Format(time.RFC3339), UTCNowISO(),
	)
	return rawToken, expiresAt, err
}

func (s *SystemDB) LookupSession(rawToken string) (*User, error) {
	if rawToken == "" {
		return nil, nil
	}
	var u User
	var roleStr, expiresStr string
	err := s.sql.QueryRow(`
		SELECT u.id, u.username, u.role, u.db_filename, u.created_at, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, hashToken(rawToken),
	).Scan(&u.ID, &u.Username, &roleStr, &u.DBFilename, &u.CreatedAt, &expiresStr)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	exp, err := time.Parse(time.RFC3339, expiresStr)
	if err != nil || time.Now().UTC().After(exp) {
		_ = s.DeleteSession(rawToken)
		return nil, nil
	}
	u.Role = UserRole(roleStr)
	return &u, nil
}

func (s *SystemDB) DeleteSession(rawToken string) error {
	if rawToken == "" {
		return nil
	}
	_, err := s.sql.Exec("DELETE FROM sessions WHERE token_hash = ?", hashToken(rawToken))
	return err
}

// -----------------------------------------------------------------------------
// API & MCP Bearer Tokens
// -----------------------------------------------------------------------------

type APIToken struct {
	ID         int64      `json:"id"`
	UserID     int64      `json:"user_id"`
	Name       string     `json:"name"`
	Scope      TokenScope `json:"scope"`
	LastUsedAt *string    `json:"last_used_at"`
	CreatedAt  string     `json:"created_at"`
}

func (s *SystemDB) CreateAPIToken(userID int64, name string, scope TokenScope) (APIToken, string, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		cleanName = "Agent token"
	}
	if _, err := ParseTokenScope(string(scope)); err != nil {
		return APIToken{}, "", err
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return APIToken{}, "", err
	}
	rawToken := "cr_" + hex.EncodeToString(buf)
	now := UTCNowISO()
	res, err := s.sql.Exec(
		"INSERT INTO api_tokens (user_id, name, scope, token_hash, created_at) VALUES (?, ?, ?, ?, ?)",
		userID, cleanName, string(scope), hashToken(rawToken), now,
	)
	if err != nil {
		return APIToken{}, "", err
	}
	id, _ := res.LastInsertId()
	return APIToken{ID: id, UserID: userID, Name: cleanName, Scope: scope, CreatedAt: now}, rawToken, nil
}

func (s *SystemDB) ListAPITokens(userID int64) ([]APIToken, error) {
	rows, err := s.sql.Query(
		"SELECT id, user_id, name, scope, last_used_at, created_at FROM api_tokens WHERE user_id = ? ORDER BY id DESC",
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIToken{}
	for rows.Next() {
		var t APIToken
		var scopeStr string
		var lastUsed sql.NullString
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &scopeStr, &lastUsed, &t.CreatedAt); err != nil {
			return nil, err
		}
		t.Scope = TokenScope(scopeStr)
		if lastUsed.Valid {
			v := lastUsed.String
			t.LastUsedAt = &v
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *SystemDB) DeleteAPIToken(userID, tokenID int64) (bool, error) {
	res, err := s.sql.Exec("DELETE FROM api_tokens WHERE id = ? AND user_id = ?", tokenID, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *SystemDB) LookupAPIToken(rawToken string) (*User, TokenScope, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, "", nil
	}
	var u User
	var roleStr, scopeStr string
	var tokenID int64
	err := s.sql.QueryRow(`
		SELECT t.id, t.scope, u.id, u.username, u.role, u.db_filename, u.created_at
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ?`, hashToken(rawToken),
	).Scan(&tokenID, &scopeStr, &u.ID, &u.Username, &roleStr, &u.DBFilename, &u.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	u.Role = UserRole(roleStr)
	_, _ = s.sql.Exec("UPDATE api_tokens SET last_used_at = ? WHERE id = ?", UTCNowISO(), tokenID)
	return &u, TokenScope(scopeStr), nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// -----------------------------------------------------------------------------
// UserSpace & SpaceManager — Portable per-user SQLite DB + isolated caches
// -----------------------------------------------------------------------------

type UserSpace struct {
	User    User
	DB      *DB
	DBPath  string
	Refresh *RefreshMachine

	cacheMu       sync.RWMutex
	bootstrapJSON []byte
	bootstrapAt   time.Time
	cacheRevision uint64
	tickets       map[string]rankTicket
	bootstrapIDs  []int64
}

func (u *UserSpace) InvalidateBootstrap() {
	u.cacheMu.Lock()
	u.cacheRevision++
	u.bootstrapJSON = nil
	u.bootstrapIDs = nil
	u.cacheMu.Unlock()
}

type SpaceManager struct {
	usersDir string
	mu       sync.Mutex
	spaces   map[int64]*UserSpace
}

func NewSpaceManager(dataDir string) (*SpaceManager, error) {
	usersDir := filepath.Join(dataDir, "users")
	if err := os.MkdirAll(usersDir, 0o755); err != nil {
		return nil, err
	}
	return &SpaceManager{usersDir: usersDir, spaces: map[int64]*UserSpace{}}, nil
}

func (m *SpaceManager) UserDBPath(u User) string {
	return filepath.Join(m.usersDir, u.DBFilename)
}

// AdoptExistingDB copies a legacy feedreader.db into the first admin user's portable DB path.
func (m *SpaceManager) AdoptExistingDB(u User, srcPath string) error {
	if srcPath == "" {
		return nil
	}
	info, err := os.Stat(srcPath)
	if err != nil || info.IsDir() {
		return nil
	}
	destPath := m.UserDBPath(u)
	if _, err := os.Stat(destPath); err == nil {
		return nil // already exists
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer dst.Close()
	_, err = io.Copy(dst, src)
	return err
}

func (m *SpaceManager) Get(u User) (*UserSpace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sp, ok := m.spaces[u.ID]; ok {
		return sp, nil
	}
	dbPath := m.UserDBPath(u)
	db, err := OpenDB(dbPath)
	if err != nil {
		return nil, err
	}
	sp := &UserSpace{
		User:    u,
		DB:      db,
		DBPath:  dbPath,
		Refresh: NewRefreshMachine(),
	}
	m.spaces[u.ID] = sp
	return sp, nil
}

func (m *SpaceManager) InvalidateAllBootstraps() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sp := range m.spaces {
		sp.InvalidateBootstrap()
	}
}

func (m *SpaceManager) CloseUser(userID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sp, ok := m.spaces[userID]; ok {
		_ = sp.DB.Close()
		delete(m.spaces, userID)
	}
}

func (m *SpaceManager) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, sp := range m.spaces {
		_ = sp.DB.Close()
		delete(m.spaces, id)
	}
}
