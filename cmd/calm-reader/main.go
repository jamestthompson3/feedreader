package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"calm-reader/internal/reader"
	"calm-reader/web"
)

func main() {
	host := flag.String("host", "127.0.0.1", "Host interface to bind (use 0.0.0.0 for LAN/Tailscale)")
	port := flag.Int("port", 8000, "Port to listen on")
	dataDir := flag.String("data-dir", "data", "Data directory for system.db, discovery.db, users/*.db, and yt-dlp")
	legacyDB := flag.String("import-db", "feedreader.db", "Optional existing single-user SQLite DB to adopt for the first admin user")
	adminUser := flag.String("admin-user", os.Getenv("CALM_ADMIN_USER"), "Initial admin username (non-interactive setup)")
	adminPass := flag.String("admin-pass", os.Getenv("CALM_ADMIN_PASS"), "Initial admin password (non-interactive setup)")
	disableSignup := flag.Bool("disable-signup", false, "Disable self-service account creation (admin can still add users)")
	noYTDLPUpdate := flag.Bool("no-ytdlp-autoupdate", false, "Disable background yt-dlp auto-updater")
	flag.Parse()

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Fatalf("failed to create data dir %q: %v", *dataDir, err)
	}

	sysDB, err := reader.OpenSystemDB(filepath.Join(*dataDir, "system.db"))
	if err != nil {
		log.Fatalf("failed to open system.db: %v", err)
	}
	defer sysDB.Close()

	spaces, err := reader.NewSpaceManager(*dataDir)
	if err != nil {
		log.Fatalf("failed to initialize user space manager: %v", err)
	}
	defer spaces.CloseAll()

	discoveryDB, err := reader.OpenDB(filepath.Join(*dataDir, "discovery.db"))
	if err != nil {
		log.Fatalf("failed to open discovery.db: %v", err)
	}
	defer discoveryDB.Close()

	// Interactive (or flag/env) first-run admin setup
	if err := ensureAdminUser(sysDB, spaces, *legacyDB, *adminUser, *adminPass); err != nil {
		log.Fatalf("admin setup failed: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	audio := reader.NewAudioManager(*dataDir)
	if !*noYTDLPUpdate {
		audio.StartAutoUpdater(ctx)
	}

	fetcher := reader.NewFetcher()
	srv := reader.NewServer(sysDB, spaces, discoveryDB, fetcher, audio, web.StaticFS())
	srv.SetAllowSignup(!*disableSignup)

	addr := fmt.Sprintf("%s:%d", *host, *port)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), reader.DefaultShutdownTimeout)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	log.Printf("Calm Reader (Go) running at http://%s (data: %s)", addr, *dataDir)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}

func ensureAdminUser(sysDB *reader.SystemDB, spaces *reader.SpaceManager, legacyDB, flagUser, flagPass string) error {
	count, err := sysDB.UserCount()
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	username := strings.TrimSpace(flagUser)
	password := flagPass

	if username == "" || password == "" {
		fmt.Println("Welcome to Calm Reader! No users exist yet — let's create the admin account.")
		readerIn := bufio.NewReader(os.Stdin)

		if username == "" {
			fmt.Print("Admin username [admin]: ")
			line, _ := readerIn.ReadString('\n')
			username = strings.TrimSpace(line)
			if username == "" {
				username = "admin"
			}
		}

		for password == "" {
			p1, err := promptPassword("Admin password: ", readerIn)
			if err != nil {
				return err
			}
			if len(p1) < 4 {
				fmt.Println("Password must be at least 4 characters.")
				continue
			}
			p2, err := promptPassword("Confirm password: ", readerIn)
			if err != nil {
				return err
			}
			if p1 != p2 {
				fmt.Println("Passwords do not match. Try again.")
				continue
			}
			password = p1
		}
	}

	u, err := sysDB.CreateUser(username, password, reader.RoleAdmin)
	if err != nil {
		return err
	}
	if err := spaces.AdoptExistingDB(u, legacyDB); err == nil {
		if _, statErr := os.Stat(legacyDB); statErr == nil {
			log.Printf("Adopted existing %s into %s", legacyDB, spaces.UserDBPath(u))
		}
	}
	log.Printf("Created admin user %q (portable DB: %s)", u.Username, spaces.UserDBPath(u))
	return nil
}

func promptPassword(prompt string, fallback *bufio.Reader) (string, error) {
	fmt.Print(prompt)
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		raw, err := term.ReadPassword(fd)
		fmt.Println()
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	line, err := fallback.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
