package reader

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	ytdlpCacheTTL      = 30 * time.Minute
	ytdlpLatestAPI     = "https://api.github.com/repos/yt-dlp/yt-dlp/releases/latest"
	ytdlpUpdateCheckEvery = 24 * time.Hour
)

type ResolvedAudio struct {
	StreamURL string
	Mime      string
	Headers   map[string]string
	Duration  int
	ExpiresAt time.Time
}

// AudioManager owns the managed yt-dlp binary (with background auto-updates)
// and an in-memory TTL cache of resolved YouTube audio streams.
type AudioManager struct {
	dataDir string
	client  *http.Client
	machine *YTDLPMachine

	mu    sync.RWMutex
	cache map[string]ResolvedAudio
}

func NewAudioManager(dataDir string) *AudioManager {
	return &AudioManager{
		dataDir: dataDir,
		client:  &http.Client{Timeout: 60 * time.Second},
		machine: NewYTDLPMachine(),
		cache:   map[string]ResolvedAudio{},
	}
}

func (a *AudioManager) Status() YTDLPSnapshot {
	return a.machine.Snapshot()
}

func (a *AudioManager) managedBinaryPath() string {
	name := "yt-dlp"
	if runtime.GOOS == "windows" {
		name = "yt-dlp.exe"
	}
	return filepath.Join(a.dataDir, name)
}

func ytdlpAssetName() string {
	switch runtime.GOOS {
	case "darwin":
		return "yt-dlp_macos"
	case "windows":
		return "yt-dlp.exe"
	case "linux":
		if runtime.GOARCH == "arm64" {
			return "yt-dlp_linux_aarch64"
		}
		return "yt-dlp_linux"
	default:
		return "yt-dlp"
	}
}

// StartAutoUpdater checks for yt-dlp updates on startup and every 24 hours in the background.
func (a *AudioManager) StartAutoUpdater(ctx context.Context) {
	// Detect existing binary right away before any network call
	if p := a.findBinary(); p != "" {
		ver := a.readBinaryVersion(ctx, p)
		_ = a.machine.Transition(YTDLPReady, ver, p, "")
	}

	go func() {
		a.CheckAndUpdate(ctx)
		ticker := time.NewTicker(ytdlpUpdateCheckEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.CheckAndUpdate(ctx)
			}
		}
	}()
}

// CheckAndUpdate queries GitHub Releases for yt-dlp and atomically installs a SHA-256 verified update.
func (a *AudioManager) CheckAndUpdate(ctx context.Context) {
	_ = a.machine.Transition(YTDLPChecking, "", "", "")

	rel, err := a.fetchLatestRelease(ctx)
	if err != nil {
		// Keep existing working binary if we have one
		if p := a.findBinary(); p != "" {
			_ = a.machine.Transition(YTDLPReady, a.readBinaryVersion(ctx, p), p, "")
			return
		}
		_ = a.machine.Transition(YTDLPFailed, "", "", err.Error())
		return
	}

	managed := a.managedBinaryPath()
	currentVer := ""
	if _, statErr := os.Stat(managed); statErr == nil {
		currentVer = a.readBinaryVersion(ctx, managed)
	}
	if currentVer != "" && currentVer == rel.TagName {
		_ = a.machine.Transition(YTDLPReady, currentVer, managed, "")
		return
	}

	assetName := ytdlpAssetName()
	var assetURL, sumsURL string
	for _, asset := range rel.Assets {
		if asset.Name == assetName {
			assetURL = asset.BrowserDownloadURL
		} else if asset.Name == "SHA2-256SUMS" {
			sumsURL = asset.BrowserDownloadURL
		}
	}
	if assetURL == "" {
		if p := a.findBinary(); p != "" {
			_ = a.machine.Transition(YTDLPReady, a.readBinaryVersion(ctx, p), p, "")
			return
		}
		_ = a.machine.Transition(YTDLPFailed, "", "", "no yt-dlp release asset for "+assetName)
		return
	}

	_ = a.machine.Transition(YTDLPDownloading, "", "", "")
	if err := a.downloadAndVerify(ctx, assetName, assetURL, sumsURL, managed); err != nil {
		log.Printf("[yt-dlp] background update failed: %v", err)
		if p := a.findBinary(); p != "" {
			_ = a.machine.Transition(YTDLPReady, a.readBinaryVersion(ctx, p), p, "")
			return
		}
		_ = a.machine.Transition(YTDLPFailed, "", "", err.Error())
		return
	}

	log.Printf("[yt-dlp] updated to %s (%s)", rel.TagName, managed)
	_ = a.machine.Transition(YTDLPReady, rel.TagName, managed, "")
}

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func (a *AudioManager) fetchLatestRelease(ctx context.Context) (ghRelease, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ytdlpLatestAPI, nil)
	if err != nil {
		return ghRelease{}, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := a.client.Do(req)
	if err != nil {
		return ghRelease{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return ghRelease{}, fmt.Errorf("github API HTTP %d", resp.StatusCode)
	}
	var rel ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return ghRelease{}, err
	}
	return rel, nil
}

func (a *AudioManager) downloadAndVerify(ctx context.Context, assetName, assetURL, sumsURL, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}

	expectedHash := ""
	if sumsURL != "" {
		expectedHash = a.fetchExpectedSHA256(ctx, sumsURL, assetName)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("download HTTP %d", resp.StatusCode)
	}

	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, hasher), resp.Body); err != nil {
		f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if expectedHash != "" {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if !strings.EqualFold(actual, expectedHash) {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("SHA-256 mismatch for %s", assetName)
		}
	}

	return os.Rename(tmpPath, destPath)
}

func (a *AudioManager) fetchExpectedSHA256(ctx context.Context, sumsURL, assetName string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := a.client.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		if resp != nil {
			resp.Body.Close()
		}
		return ""
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && fields[1] == assetName {
			return fields[0]
		}
	}
	return ""
}

func (a *AudioManager) findBinary() string {
	managed := a.managedBinaryPath()
	if info, err := os.Stat(managed); err == nil && !info.IsDir() {
		return managed
	}
	if sysPath, err := exec.LookPath("yt-dlp"); err == nil {
		return sysPath
	}
	return ""
}

func (a *AudioManager) readBinaryVersion(ctx context.Context, binPath string) string {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, binPath, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ResolveYouTubeAudio returns a cached or freshly extracted direct audio stream URL.
func (a *AudioManager) ResolveYouTubeAudio(ctx context.Context, videoURL string) (ResolvedAudio, error) {
	a.mu.RLock()
	if cached, ok := a.cache[videoURL]; ok && time.Now().Before(cached.ExpiresAt) {
		a.mu.RUnlock()
		return cached, nil
	}
	a.mu.RUnlock()

	bin := a.findBinary()
	if bin == "" {
		return ResolvedAudio{}, fmt.Errorf("yt-dlp is still downloading — try again in a few seconds")
	}

	cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		cctx, bin,
		"--no-playlist", "--no-warnings", "--quiet",
		"-f", "bestaudio[ext=m4a]/bestaudio[ext=webm]/bestaudio/best",
		"-J", videoURL,
	)
	out, err := cmd.Output()
	if err != nil {
		return ResolvedAudio{}, fmt.Errorf("yt-dlp failed: %w", err)
	}

	var info struct {
		URL         string            `json:"url"`
		Ext         string            `json:"ext"`
		Duration    float64           `json:"duration"`
		HTTPHeaders map[string]string `json:"http_headers"`
	}
	if err := json.Unmarshal(out, &info); err != nil || info.URL == "" {
		return ResolvedAudio{}, fmt.Errorf("yt-dlp returned no audio stream URL")
	}

	mimeMap := map[string]string{
		"m4a":  "audio/mp4",
		"mp4":  "audio/mp4",
		"webm": "audio/webm",
		"opus": "audio/ogg",
		"ogg":  "audio/ogg",
		"mp3":  "audio/mpeg",
	}
	mime := mimeMap[strings.ToLower(info.Ext)]
	if mime == "" {
		mime = "audio/mp4"
	}

	res := ResolvedAudio{
		StreamURL: info.URL,
		Mime:      mime,
		Headers:   info.HTTPHeaders,
		Duration:  int(info.Duration),
		ExpiresAt: time.Now().Add(ytdlpCacheTTL),
	}

	a.mu.Lock()
	a.cache[videoURL] = res
	a.mu.Unlock()
	return res, nil
}
