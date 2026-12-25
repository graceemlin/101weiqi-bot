// Package bot implements a Discord bot that scrapes, caches, and visualizes
// Go puzzle skill test results from 101weiqi.com.
package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	defaultCacheDir       = "cache"
	defaultCacheFile      = "cache/friends.txt"
	defaultHistogramFile  = "cache/histogram.png"
	defaultHelpMessage    = "Usage:\n!profile <username> [-ftg]\n!compare <user1> <user2> [-ftg]\nFlags: -f (refresh cache), -t (truncate output), -g (plot histogram)"
	defaultAttentionURL   = "https://www.101weiqi.com/attionuser/"
	defaultHomeURL        = "https://www.101weiqi.com/home/"
	defaultLeaderboardURL = "https://www.101weiqi.com/guan/pop/"
	defaultLoginURL       = "https://www.101weiqi.com/login/"
	defaultLoginWQURL     = "https://www.101weiqi.com/wq/login/"
	defaultProfileURL     = "https://www.101weiqi.com/u/"

	defaultHTTPTimeout           = 30 * time.Second
	defaultCommandTimeout        = 60 * time.Second
	defaultRetryBaseDelay        = 100 * time.Millisecond
	defaultRetryMaxDelay         = 2 * time.Second
	defaultLoginFailureBaseDelay = 1 * time.Minute
	defaultLoginFailureMaxDelay  = 5 * time.Minute
	defaultMaxConcurrentCommands = 8
	defaultCommandCooldown       = 3 * time.Second
	defaultMaxFollowsPerHour     = 60
)

// Config holds configuration for a 101weiqi Discord bot instance.
type Config struct {
	// BotToken is the Discord bot authentication token.
	BotToken string
	// Username is the 101weiqi account username.
	Username string
	// Password is the 101weiqi account password.
	Password string

	// CacheDir is the directory path where leaderboard caches are saved.
	// An empty value disables disk persistence of leaderboard caches.
	CacheDir string
	// CacheFile is the file path for persisting friend username-to-userID mappings.
	// An empty value disables disk persistence of the friend cache.
	CacheFile string
	// HistogramFile is an optional file path for saving rendered histograms to disk.
	// When empty, histograms render in memory as PNG without writing to disk.
	HistogramFile string
	// HelpMessage is the text sent in response to !help.
	// If empty, DefaultConfig populates a standard usage message.
	HelpMessage string
	// GuildID restricts slash command registration to one Discord guild when non-empty.
	GuildID string
	// DisableCommandSync skips slash command registration on Ready when true.
	DisableCommandSync bool

	// AttentionURL is the 101weiqi friend request endpoint URL.
	AttentionURL string
	// HomeURL is the 101weiqi homepage URL.
	HomeURL string
	// LeaderboardURL is the 101weiqi skill test leaderboard URL prefix.
	LeaderboardURL string
	// LoginURL is the 101weiqi login page URL.
	LoginURL string
	// LoginWQURL is the 101weiqi login endpoint URL.
	LoginWQURL string
	// ProfileURL is the 101weiqi user profile URL prefix.
	ProfileURL string

	// RetryBaseDelay is the initial delay ceiling before the first leaderboard retry.
	// Subsequent retries back off exponentially with jitter up to RetryMaxDelay.
	// Zero uses the default (100ms, capped to RetryMaxDelay if smaller).
	RetryBaseDelay time.Duration
	// RetryMaxDelay caps the backoff delay between leaderboard retries.
	// Zero uses the default (2s).
	RetryMaxDelay time.Duration

	// LoginFailureBaseDelay sets the initial cooldown after a failed login.
	// Zero uses the default (1m).
	LoginFailureBaseDelay time.Duration
	// LoginFailureMaxDelay caps the exponential cooldown after repeated login failures.
	// Zero uses the default (5m).
	LoginFailureMaxDelay time.Duration
	// AllowDeferredLogin logs an initial login failure in Init instead of returning an error.
	AllowDeferredLogin bool

	// HTTPTimeout is the timeout applied to HTTP requests when HTTPClient is nil.
	// Zero uses the default (30s).
	HTTPTimeout time.Duration
	// CommandTimeout caps total execution time for a single Discord command.
	// Zero uses the default (60s).
	CommandTimeout time.Duration
	// MaxConcurrentCommands caps active profile and compare commands.
	// Zero uses the default (8).
	MaxConcurrentCommands int
	// CommandCooldown sets the minimum interval between commands from one Discord user.
	// Zero disables per-user cooldown; DefaultConfig sets 3s.
	CommandCooldown time.Duration
	// MaxFollowsPerHour caps new 101weiqi friend additions per rolling hour.
	// Zero uses the default (60).
	MaxFollowsPerHour int
	// HTTPClient optionally overrides the HTTP client (primarily for testing).
	// A non-nil Jar is required for authenticated sessions (Init and command handling).
	HTTPClient *http.Client
}

// DefaultConfig returns a Config populated with standard 101weiqi URLs,
// local cache paths, help text, and retry/timeout defaults.
func DefaultConfig() Config {
	return Config{
		CacheDir:              defaultCacheDir,
		CacheFile:             defaultCacheFile,
		HistogramFile:         defaultHistogramFile,
		HelpMessage:           defaultHelpMessage,
		AttentionURL:          defaultAttentionURL,
		HomeURL:               defaultHomeURL,
		LeaderboardURL:        defaultLeaderboardURL,
		LoginURL:              defaultLoginURL,
		LoginWQURL:            defaultLoginWQURL,
		ProfileURL:            defaultProfileURL,
		RetryBaseDelay:        defaultRetryBaseDelay,
		RetryMaxDelay:         defaultRetryMaxDelay,
		LoginFailureBaseDelay: defaultLoginFailureBaseDelay,
		LoginFailureMaxDelay:  defaultLoginFailureMaxDelay,
		HTTPTimeout:           defaultHTTPTimeout,
		CommandTimeout:        defaultCommandTimeout,
		MaxConcurrentCommands: defaultMaxConcurrentCommands,
		CommandCooldown:       defaultCommandCooldown,
		MaxFollowsPerHour:     defaultMaxFollowsPerHour,
	}
}

func (c Config) withDefaults() (Config, error) {
	if c.HTTPTimeout < 0 {
		return Config{}, fmt.Errorf("HTTPTimeout must be non-negative, got %v", c.HTTPTimeout)
	}
	if c.CommandTimeout < 0 {
		return Config{}, fmt.Errorf("CommandTimeout must be non-negative, got %v", c.CommandTimeout)
	}
	if c.MaxConcurrentCommands < 0 {
		return Config{}, fmt.Errorf("MaxConcurrentCommands must be non-negative, got %d", c.MaxConcurrentCommands)
	}
	if c.CommandCooldown < 0 {
		return Config{}, fmt.Errorf("CommandCooldown must be non-negative, got %v", c.CommandCooldown)
	}
	if c.MaxFollowsPerHour < 0 {
		return Config{}, fmt.Errorf("MaxFollowsPerHour must be non-negative, got %d", c.MaxFollowsPerHour)
	}
	if c.RetryBaseDelay < 0 {
		return Config{}, fmt.Errorf("RetryBaseDelay must be non-negative, got %v", c.RetryBaseDelay)
	}
	if c.RetryMaxDelay < 0 {
		return Config{}, fmt.Errorf("RetryMaxDelay must be non-negative, got %v", c.RetryMaxDelay)
	}
	if c.LoginFailureBaseDelay < 0 {
		return Config{}, fmt.Errorf("LoginFailureBaseDelay must be non-negative, got %v", c.LoginFailureBaseDelay)
	}
	if c.LoginFailureMaxDelay < 0 {
		return Config{}, fmt.Errorf("LoginFailureMaxDelay must be non-negative, got %v", c.LoginFailureMaxDelay)
	}

	if c.AttentionURL == "" {
		c.AttentionURL = defaultAttentionURL
	}
	if c.HomeURL == "" {
		c.HomeURL = defaultHomeURL
	}
	if c.LeaderboardURL == "" {
		c.LeaderboardURL = defaultLeaderboardURL
	}
	if c.LoginURL == "" {
		c.LoginURL = defaultLoginURL
	}
	if c.LoginWQURL == "" {
		c.LoginWQURL = defaultLoginWQURL
	}
	if c.ProfileURL == "" {
		c.ProfileURL = defaultProfileURL
	}
	if c.HTTPTimeout == 0 {
		c.HTTPTimeout = defaultHTTPTimeout
	}
	if c.CommandTimeout == 0 {
		c.CommandTimeout = defaultCommandTimeout
	}
	if c.MaxConcurrentCommands == 0 {
		c.MaxConcurrentCommands = defaultMaxConcurrentCommands
	}
	if c.MaxFollowsPerHour == 0 {
		c.MaxFollowsPerHour = defaultMaxFollowsPerHour
	}
	if c.RetryMaxDelay == 0 {
		c.RetryMaxDelay = defaultRetryMaxDelay
	}
	if c.RetryBaseDelay == 0 {
		c.RetryBaseDelay = min(defaultRetryBaseDelay, c.RetryMaxDelay)
	}
	if c.RetryMaxDelay < c.RetryBaseDelay {
		c.RetryMaxDelay = c.RetryBaseDelay
	}
	if c.LoginFailureMaxDelay == 0 {
		c.LoginFailureMaxDelay = defaultLoginFailureMaxDelay
	}
	if c.LoginFailureBaseDelay == 0 {
		c.LoginFailureBaseDelay = min(defaultLoginFailureBaseDelay, c.LoginFailureMaxDelay)
	}
	if c.LoginFailureMaxDelay < c.LoginFailureBaseDelay {
		c.LoginFailureMaxDelay = c.LoginFailureBaseDelay
	}

	return c, nil
}

type discordSender interface {
	ChannelMessageSendComplex(channelID string, data *discordgo.MessageSend, options ...discordgo.RequestOption) (*discordgo.Message, error)
	ChannelFileSend(channelID, name string, r io.Reader, options ...discordgo.RequestOption) (*discordgo.Message, error)
}

type discordSession interface {
	AddHandler(handler any) func()
	SetIntents(intents discordgo.Intent)
	Open() error
	Close() error
}

type discordgoSessionAdapter struct {
	*discordgo.Session
}

func (a discordgoSessionAdapter) SetIntents(intents discordgo.Intent) {
	a.Identify.Intents = intents
}

// Bot manages 101weiqi HTTP sessions, caches, and Discord command handling.
type Bot struct {
	cfg    Config
	client *http.Client

	// Acquire loginMu before sessionRWMu. Never acquire loginMu while holding sessionRWMu.
	loginMu             sync.Mutex
	sessionRWMu         sync.RWMutex
	sessionEpoch        atomic.Uint64
	loginFailures       int
	loginBlockedUntil   time.Time
	sessionCookieDomain string
	sessionCookiePath   string

	// Acquire friendWriteMu before friendCacheMu.
	// Never hold friendCacheMu and skillTestCacheMu at the same time.
	friendWriteMu sync.Mutex
	friendCacheMu sync.RWMutex
	cachedFriends map[string]string
	friendEpoch   uint64

	// Acquire skillTestWriteMu or skillTestOverflowWriteMu before skillTestCacheMu.
	skillTestWriteMu         [numSkillTestLevels + 1]sync.Mutex
	skillTestOverflowWriteMu sync.Mutex
	skillTestCacheMu         sync.RWMutex
	skillTestCaches          map[int]string
	leaderboardEpoch         uint64

	graphMu sync.Mutex

	cmdSem            chan struct{}
	limitMu           sync.Mutex
	userLastCommand   map[string]time.Time
	followTimestamps  []time.Time
	leaderboardFlight singleFlight[map[int]string]
	friendFlight      singleFlight[struct{}]

	commandSyncMu  sync.Mutex
	commandsSynced bool

	handlerMu      sync.Mutex
	handlerStopped bool
	runCtx         context.Context
	handlerWG      sync.WaitGroup

	sessionFactory func(token string) (discordSession, error)
	sleep          func(time.Duration)
	now            func() time.Time
	randFloat64    func() float64
}

// New constructs a Bot from cfg, initializing its HTTP client and in-memory caches.
// Call Init before Run to authenticate with 101weiqi and load persisted caches.
func New(cfg Config) (*Bot, error) {
	resolved, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}

	httpClient := resolved.HTTPClient
	if httpClient == nil {
		// create a cookiejar to store cookies
		jar, err := cookiejar.New(nil)
		if err != nil {
			return nil, fmt.Errorf("creating cookiejar: %w", err)
		}
		var transport http.RoundTripper
		if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
			// Keep idle connections for concurrent skill test fetches.
			cloned := dt.Clone()
			if cloned.MaxIdleConnsPerHost < numSkillTestLevels {
				cloned.MaxIdleConnsPerHost = numSkillTestLevels
			}
			if cloned.MaxIdleConns > 0 && cloned.MaxIdleConns < cloned.MaxIdleConnsPerHost {
				cloned.MaxIdleConns = cloned.MaxIdleConnsPerHost
			}
			transport = cloned
		}
		// set Jar field of Client struct to newly created cookiejar
		httpClient = &http.Client{
			Jar:       jar,
			Timeout:   resolved.HTTPTimeout,
			Transport: transport,
		}
	}

	return &Bot{
		cfg:             resolved,
		client:          httpClient,
		cachedFriends:   make(map[string]string),
		skillTestCaches: make(map[int]string),
		cmdSem:          make(chan struct{}, resolved.MaxConcurrentCommands),
		userLastCommand: make(map[string]time.Time),
		now:             time.Now,
		randFloat64:     rand.Float64,
	}, nil
}

// Init authenticates with 101weiqi and loads persisted friend and leaderboard caches.
func (b *Bot) Init() error {
	b.cleanupStaleTempFiles()

	// initial 101weiqi login
	if err := b.login(context.Background()); err != nil {
		if !b.cfg.AllowDeferredLogin {
			return fmt.Errorf("initial 101weiqi login: %w", err)
		}
		log.Printf("Warning: initial 101weiqi login failed; retrying on demand: %v", err)
	}

	// initialize cache, populate cache
	b.friendCacheMu.Lock()
	b.cachedFriends = make(map[string]string)
	b.friendCacheMu.Unlock()
	if err := b.loadFriendCache(); err != nil {
		return fmt.Errorf("loading friend cache: %w", err)
	}

	// initialize skill test caches, populate caches
	b.skillTestCacheMu.Lock()
	b.skillTestCaches = make(map[int]string)
	b.skillTestCacheMu.Unlock()
	if b.cfg.CacheDir != "" {
		if err := os.MkdirAll(b.cfg.CacheDir, 0o700); err != nil {
			return fmt.Errorf("creating cache directory: %w", err)
		}
	}
	if err := b.loadSkillTestCaches(); err != nil {
		return fmt.Errorf("loading skill test caches: %w", err)
	}

	return nil
}

func (b *Bot) newSession(token string) (discordSession, error) {
	if b.sessionFactory != nil {
		return b.sessionFactory(token)
	}
	session, err := discordgo.New("Bot " + token)
	if err != nil {
		return nil, err
	}
	return discordgoSessionAdapter{Session: session}, nil
}

// Run starts the Discord bot session and blocks until ctx is canceled.
func (b *Bot) Run(ctx context.Context) error {
	if strings.TrimSpace(b.cfg.BotToken) == "" {
		return errors.New("Discord bot token is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	b.handlerMu.Lock()
	b.runCtx = runCtx
	b.handlerStopped = false
	b.handlerMu.Unlock()

	session, err := b.newSession(b.cfg.BotToken)
	if err != nil {
		return fmt.Errorf("creating Discord session: %w", err)
	}

	removeReady := session.AddHandler(b.onReady)
	removeHandler := session.AddHandler(b.newMessage)
	session.SetIntents(discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent)

	if err := session.Open(); err != nil {
		removeHandler()
		removeReady()
		return fmt.Errorf("opening Discord session: %w", err)
	}

	fmt.Println("Bot running....")
	<-runCtx.Done()

	// Remove handlers and close the session before waiting so no new handler enters handlerWG.
	removeHandler()
	removeReady()
	closeErr := session.Close()

	b.handlerMu.Lock()
	b.handlerStopped = true
	b.handlerMu.Unlock()

	cancelRun()
	b.handlerWG.Wait()
	if b.client != nil {
		b.client.CloseIdleConnections()
	}

	if closeErr != nil {
		return fmt.Errorf("closing Discord session: %w", closeErr)
	}
	return nil
}

func (b *Bot) baseContext() context.Context {
	b.handlerMu.Lock()
	ctx := b.runCtx
	b.handlerMu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (b *Bot) commandContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if b.cfg.CommandTimeout > 0 {
		return context.WithTimeout(parent, b.cfg.CommandTimeout)
	}
	return context.WithCancel(parent)
}

func (b *Bot) currentTime() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (b *Bot) hasSessionCookie(homeURL *url.URL) bool {
	if b.client == nil || b.client.Jar == nil {
		return false
	}
	for _, cookie := range b.client.Jar.Cookies(homeURL) {
		if cookie.Name == "sessionid" && cookie.Value != "" {
			return true
		}
	}
	return false
}

func (b *Bot) clearSessionCookieLocked(targetURL *url.URL) {
	if b.client == nil || b.client.Jar == nil || targetURL == nil {
		return
	}
	path := b.sessionCookiePath
	if path == "" {
		path = "/"
	}
	cookies := []*http.Cookie{
		{Name: "sessionid", Value: "", Path: path, MaxAge: -1},
	}
	if path != "/" {
		cookies = append(cookies, &http.Cookie{Name: "sessionid", Value: "", Path: "/", MaxAge: -1})
	}
	if b.sessionCookieDomain != "" {
		cookies = append(cookies, &http.Cookie{
			Name:   "sessionid",
			Value:  "",
			Domain: b.sessionCookieDomain,
			Path:   path,
			MaxAge: -1,
		})
	}
	host := targetURL.Hostname()
	if net.ParseIP(host) == nil && strings.Count(host, ".") >= 2 {
		if idx := strings.IndexByte(host, '.'); idx >= 0 {
			parent := host[idx:]
			if parent != b.sessionCookieDomain {
				cookies = append(cookies, &http.Cookie{
					Name:   "sessionid",
					Value:  "",
					Domain: parent,
					Path:   "/",
					MaxAge: -1,
				})
			}
		}
	}
	b.client.Jar.SetCookies(targetURL, cookies)
}

func (b *Bot) loginFailureCooldown(failures int) time.Duration {
	base := b.cfg.LoginFailureBaseDelay
	maxDelay := b.cfg.LoginFailureMaxDelay
	if base <= 0 || maxDelay <= 0 {
		return 0
	}
	delay := base
	for i := 1; i < failures; i++ {
		if delay > maxDelay/2 {
			delay = maxDelay
			break
		}
		delay *= 2
	}
	if delay > maxDelay {
		return maxDelay
	}
	return delay
}

func (b *Bot) ensureSession(ctx context.Context) error {
	if b.client == nil || b.client.Jar == nil {
		return errors.New("HTTP client cookie jar is not initialized")
	}

	homeURLObject, err := url.Parse(b.cfg.HomeURL)
	if err != nil {
		return fmt.Errorf("parsing 101weiqi homepage URL: %w", err)
	}

	if b.hasSessionCookie(homeURLObject) {
		return nil
	}

	b.loginMu.Lock()
	defer b.loginMu.Unlock()

	if b.hasSessionCookie(homeURLObject) {
		return nil
	}

	// note when new sessions are needed
	log.Println("101weiqi session expired; starting new session")

	if err := b.loginLocked(ctx); err != nil {
		return err
	}

	if !b.hasSessionCookie(homeURLObject) {
		return errors.New("sessionid cookie not present after login")
	}

	return nil
}

// refreshSession clears a revoked sessionid cookie and logs in again.
// Callers must not hold sessionRWMu.
func (b *Bot) refreshSession(ctx context.Context, failedEpoch uint64) error {
	if b.client == nil || b.client.Jar == nil {
		return errors.New("HTTP client cookie jar is not initialized")
	}

	homeURLObject, err := url.Parse(b.cfg.HomeURL)
	if err != nil {
		return fmt.Errorf("parsing 101weiqi homepage URL: %w", err)
	}

	b.loginMu.Lock()
	defer b.loginMu.Unlock()

	if b.sessionEpoch.Load() != failedEpoch && b.hasSessionCookie(homeURLObject) {
		return nil
	}

	log.Println("101weiqi session rejected by server; starting new session")
	b.clearSessionCookieLocked(homeURLObject)
	if loginWQURL, parseErr := url.Parse(b.cfg.LoginWQURL); parseErr == nil && loginWQURL.Host != "" && loginWQURL.Host != homeURLObject.Host {
		b.clearSessionCookieLocked(loginWQURL)
	}

	if err := b.loginLocked(ctx); err != nil {
		return err
	}

	if !b.hasSessionCookie(homeURLObject) {
		return errors.New("sessionid cookie not present after login")
	}

	return nil
}

func (b *Bot) newMessage(session *discordgo.Session, message *discordgo.MessageCreate) {
	b.handlerMu.Lock()
	if b.handlerStopped {
		b.handlerMu.Unlock()
		return
	}
	parentCtx := b.runCtx
	b.handlerWG.Add(1)
	b.handlerMu.Unlock()
	defer b.handlerWG.Done()

	var botUserID string
	if session != nil && session.State != nil && session.State.User != nil {
		botUserID = session.State.User.ID
	}
	ctx, cancel := b.commandContext(parentCtx)
	defer cancel()
	b.handleMessageContext(ctx, session, botUserID, message)
}

func (b *Bot) handleMessage(session discordSender, botUserID string, message *discordgo.MessageCreate) {
	ctx, cancel := b.commandContext(context.Background())
	defer cancel()
	b.handleMessageContext(ctx, session, botUserID, message)
}

func (b *Bot) handleMessageContext(ctx context.Context, session discordSender, botUserID string, message *discordgo.MessageCreate) {
	if message == nil || message.Author == nil || message.Author.Bot {
		return
	}

	// prevent bot from responding to its own message
	if botUserID != "" && message.Author.ID == botUserID {
		return
	}

	fields := strings.Fields(message.Content)
	if len(fields) == 0 {
		return
	}

	switch fields[0] {
	case "!help":
		_ = sendChannelMessage(session, message.ChannelID, b.cfg.HelpMessage)
		return
	case "!profile":
		username, flags, ok := parseProfileArgs(session, message.ChannelID, fields)
		if !ok {
			return
		}
		if !b.prepareCommandSession(ctx, session, message.ChannelID, message.Author.ID) {
			return
		}
		defer b.releaseCommandSlot()
		b.runProfileStats(ctx, message, session, username, flags)
	case "!compare":
		username1, username2, flags, ok := parseCompareArgs(session, message.ChannelID, fields)
		if !ok {
			return
		}
		if !b.prepareCommandSession(ctx, session, message.ChannelID, message.Author.ID) {
			return
		}
		defer b.releaseCommandSlot()
		b.runComparisonStats(ctx, message, session, username1, username2, flags)
	}
}

func (b *Bot) prepareCommandSession(ctx context.Context, session discordSender, channelID, userID string) bool {
	if remaining, ok := b.checkUserCooldown(userID); !ok {
		wait := max(remaining.Round(time.Second), time.Second)
		_ = sendChannelMessage(session, channelID, fmt.Sprintf("Please wait %v before running another command.", wait))
		return false
	}
	if !b.acquireCommandSlot() {
		_ = sendChannelMessage(session, channelID, "Bot is busy. Please try again in a moment.")
		return false
	}
	if err := b.ensureSession(ctx); err != nil {
		b.releaseCommandSlot()
		log.Println("Error refreshing 101weiqi session:", err)
		_ = sendChannelMessage(session, channelID, "the cookies aren't cookie-ing, please fix me :(")
		return false
	}
	return true
}
