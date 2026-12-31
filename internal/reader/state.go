package reader

import (
	"fmt"
	"sync"
)

// -----------------------------------------------------------------------------
// 1. PostState — Explicit lifecycle state machine for every article/episode
// -----------------------------------------------------------------------------

type PostState string

const (
	PostUnread     PostState = "unread"
	PostInProgress PostState = "in_progress"
	PostRead       PostState = "read"
	PostDismissed  PostState = "dismissed"
)

type PostEvent string

const (
	PostEventOpen       PostEvent = "open"
	PostEventProgress   PostEvent = "progress"
	PostEventDismiss    PostEvent = "dismiss"
	PostEventRestore    PostEvent = "restore"
	PostEventMarkRead   PostEvent = "mark_read"
	PostEventMarkUnread PostEvent = "mark_unread"
)

// NextPostState computes the next PostState given the current state, an event,
// and an optional scroll/playback progress ratio in [0.0, 1.0].
func NextPostState(current PostState, event PostEvent, progress float64) (PostState, error) {
	switch event {
	case PostEventOpen:
		if current == PostRead {
			return PostRead, nil
		}
		if progress >= 0.90 {
			return PostRead, nil
		}
		return PostInProgress, nil

	case PostEventProgress:
		if current == PostDismissed {
			return PostDismissed, nil
		}
		if progress >= 0.90 {
			return PostRead, nil
		}
		if progress >= 0.05 || current == PostInProgress {
			return PostInProgress, nil
		}
		return PostUnread, nil

	case PostEventDismiss:
		return PostDismissed, nil

	case PostEventRestore:
		if current != PostDismissed {
			return current, nil
		}
		return PostUnread, nil

	case PostEventMarkRead:
		return PostRead, nil

	case PostEventMarkUnread:
		return PostUnread, nil

	default:
		return current, fmt.Errorf("unknown post event: %q", event)
	}
}

// DerivePostState maps persisted SQLite fields to an explicit PostState.
func DerivePostState(openedAt, dismissedAt string, progress float64) PostState {
	if dismissedAt != "" {
		return PostDismissed
	}
	if openedAt == "" {
		return PostUnread
	}
	if progress >= 0.90 {
		return PostRead
	}
	return PostInProgress
}

// -----------------------------------------------------------------------------
// 2. FeedLevel — Explicit subscription tier
// -----------------------------------------------------------------------------

type FeedLevel string

const (
	LevelPinned   FeedLevel = "pinned"
	LevelRegular  FeedLevel = "regular"
	LevelQuiet    FeedLevel = "quiet"
	LevelBookmark FeedLevel = "bookmark"
	LevelPool     FeedLevel = "pool"
)

func ParseFeedLevel(raw string) (FeedLevel, error) {
	switch FeedLevel(raw) {
	case LevelPinned, LevelRegular, LevelQuiet, LevelBookmark, LevelPool:
		return FeedLevel(raw), nil
	default:
		return "", fmt.Errorf("invalid subscription level: %q", raw)
	}
}

func (l FeedLevel) VisibleInMenu() bool {
	return l == LevelPinned || l == LevelRegular || l == LevelQuiet
}

func (l FeedLevel) VisibleInShelf() bool {
	return l != LevelPool
}

func (l FeedLevel) VisibleInChefsChoice() bool {
	return l == LevelPinned || l == LevelRegular || l == LevelQuiet
}

func (l FeedLevel) IsDiscoveryPool() bool {
	return l == LevelPool
}

// -----------------------------------------------------------------------------
// 3. FeedOrder & Theme — Explicit setting enums
// -----------------------------------------------------------------------------

type FeedOrder string

const (
	OrderChronological FeedOrder = "chronological"
	OrderChefsChoice   FeedOrder = "chefs-choice"
)

func ParseFeedOrder(raw string) (FeedOrder, error) {
	switch FeedOrder(raw) {
	case OrderChronological, OrderChefsChoice:
		return FeedOrder(raw), nil
	default:
		return "", fmt.Errorf("invalid feed_order: %q", raw)
	}
}

type Theme string

const (
	ThemePaper    Theme = "paper"
	ThemeSepia    Theme = "sepia"
	ThemeEInk     Theme = "eink"
	ThemeEInkDark Theme = "eink-dark"
	ThemeDusk     Theme = "dusk"
	ThemeMidnight Theme = "midnight"
)

func ParseTheme(raw string) (Theme, error) {
	switch Theme(raw) {
	case ThemePaper, ThemeSepia, ThemeEInk, ThemeEInkDark, ThemeDusk, ThemeMidnight:
		return Theme(raw), nil
	default:
		return "", fmt.Errorf("invalid theme: %q", raw)
	}
}

type DiscoveryScope string

const (
	DiscoveryScopeShared DiscoveryScope = "shared"
	DiscoveryScopeMine   DiscoveryScope = "mine"
)

func ParseDiscoveryScope(raw string) (DiscoveryScope, error) {
	switch DiscoveryScope(raw) {
	case DiscoveryScopeShared, DiscoveryScopeMine:
		return DiscoveryScope(raw), nil
	default:
		return "", fmt.Errorf("invalid discovery_scope: %q", raw)
	}
}

type TokenScope string

const (
	ScopeRead      TokenScope = "read"
	ScopeReadWrite TokenScope = "read_write"
)

func ParseTokenScope(raw string) (TokenScope, error) {
	switch TokenScope(raw) {
	case ScopeRead, ScopeReadWrite:
		return TokenScope(raw), nil
	default:
		return "", fmt.Errorf("invalid token scope: %q (expected read or read_write)", raw)
	}
}

func (s TokenScope) CanWrite() bool {
	return s == ScopeReadWrite
}

// -----------------------------------------------------------------------------
// 4. RefreshMachine — Thread-safe state machine for background feed refreshes
// -----------------------------------------------------------------------------

type RefreshState string

const (
	RefreshIdle    RefreshState = "idle"
	RefreshRunning RefreshState = "running"
)

type RefreshSnapshot struct {
	State          RefreshState `json:"state"`
	Running        bool         `json:"running"`
	Total          int          `json:"total"`
	Completed      int          `json:"completed"`
	Errors         int          `json:"errors"`
	LastFinishedAt *string      `json:"last_finished_at"`
}

type RefreshMachine struct {
	mu             sync.Mutex
	state          RefreshState
	total          int
	completed      int
	errors         int
	lastFinishedAt string
}

func NewRefreshMachine() *RefreshMachine {
	return &RefreshMachine{state: RefreshIdle}
}

// Start transitions Idle -> Running. Returns false if already running.
func (m *RefreshMachine) Start(total int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != RefreshIdle {
		return false
	}
	m.state = RefreshRunning
	m.total = total
	m.completed = 0
	m.errors = 0
	return true
}

func (m *RefreshMachine) RecordProgress(hadError bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != RefreshRunning {
		return
	}
	m.completed++
	if hadError {
		m.errors++
	}
}

// Finish transitions Running -> Idle.
func (m *RefreshMachine) Finish(nowISO string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = RefreshIdle
	m.lastFinishedAt = nowISO
}

func (m *RefreshMachine) Snapshot() RefreshSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	var finished *string
	if m.lastFinishedAt != "" {
		s := m.lastFinishedAt
		finished = &s
	}
	return RefreshSnapshot{
		State:          m.state,
		Running:        m.state == RefreshRunning,
		Total:          m.total,
		Completed:      m.completed,
		Errors:         m.errors,
		LastFinishedAt: finished,
	}
}

// -----------------------------------------------------------------------------
// 5. YTDLPMachine — Explicit state machine for managed yt-dlp auto-updater
// -----------------------------------------------------------------------------

type YTDLPState string

const (
	YTDLPMissing     YTDLPState = "missing"
	YTDLPChecking    YTDLPState = "checking"
	YTDLPDownloading YTDLPState = "downloading"
	YTDLPReady       YTDLPState = "ready"
	YTDLPFailed      YTDLPState = "failed"
)

var allowedYTDLPTransitions = map[YTDLPState]map[YTDLPState]bool{
	YTDLPMissing:     {YTDLPChecking: true, YTDLPDownloading: true, YTDLPReady: true, YTDLPFailed: true},
	YTDLPChecking:    {YTDLPDownloading: true, YTDLPReady: true, YTDLPFailed: true, YTDLPMissing: true},
	YTDLPDownloading: {YTDLPReady: true, YTDLPFailed: true},
	YTDLPReady:       {YTDLPChecking: true, YTDLPDownloading: true, YTDLPFailed: true},
	YTDLPFailed:      {YTDLPChecking: true, YTDLPDownloading: true, YTDLPReady: true},
}

type YTDLPSnapshot struct {
	State   YTDLPState `json:"state"`
	Version string     `json:"version"`
	Path    string     `json:"path"`
	Error   string     `json:"error,omitempty"`
}

type YTDLPMachine struct {
	mu      sync.Mutex
	state   YTDLPState
	version string
	path    string
	lastErr string
}

func NewYTDLPMachine() *YTDLPMachine {
	return &YTDLPMachine{state: YTDLPMissing}
}

func (m *YTDLPMachine) Transition(next YTDLPState, version, path, errMsg string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != next && !allowedYTDLPTransitions[m.state][next] {
		return fmt.Errorf("invalid yt-dlp state transition: %s -> %s", m.state, next)
	}
	m.state = next
	if version != "" {
		m.version = version
	}
	if path != "" {
		m.path = path
	}
	m.lastErr = errMsg
	return nil
}

func (m *YTDLPMachine) Snapshot() YTDLPSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return YTDLPSnapshot{
		State:   m.state,
		Version: m.version,
		Path:    m.path,
		Error:   m.lastErr,
	}
}
