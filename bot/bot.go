package bot

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"
)

type discordSender interface {
	ChannelMessageSend(channelID, content string, options ...discordgo.RequestOption) (*discordgo.Message, error)
	ChannelFileSend(channelID, name string, r io.Reader, options ...discordgo.RequestOption) (*discordgo.Message, error)
}

var (
	// BotToken is the Discord bot authentication token.
	BotToken string
	// LoginURL is the 101weiqi login page URL.
	LoginURL string
	// LoginWQURL is the 101weiqi login endpoint URL.
	LoginWQURL string
	// HomeURL is the 101weiqi homepage URL.
	HomeURL string
	// CacheDir is the directory path where leaderboard caches are saved.
	CacheDir string
	// HelpMessage is the text sent in response to !help.
	HelpMessage string

	client  *http.Client
	loginMu sync.Mutex
)

// Init initializes the HTTP client with a cookie jar, logs in to 101weiqi, and loads caches.
func Init() error {
	// create a cookiejar to store cookies
	jar, err := cookiejar.New(nil)
	if err != nil {
		return fmt.Errorf("creating cookiejar: %w", err)
	}

	// set Jar field of Client struct to newly created cookiejar
	client = &http.Client{
		Jar:     jar,
		Timeout: 30 * time.Second,
	}

	// initial 101weiqi login
	if err := login(); err != nil {
		return fmt.Errorf("initial 101weiqi login: %w", err)
	}

	// initialize cache, populate cache
	friendCacheMu.Lock()
	cachedFriendsMap = make(map[string]string)
	friendCacheMu.Unlock()
	if err := loadFriendCache(); err != nil {
		return fmt.Errorf("loading friend cache: %w", err)
	}

	// initialize skill test caches, populate caches
	skillTestCacheMu.Lock()
	skillTestCaches = make(map[int]string)
	skillTestCacheMu.Unlock()
	if CacheDir != "" {
		if err := os.MkdirAll(CacheDir, 0o755); err != nil {
			return fmt.Errorf("creating cache directory: %w", err)
		}
	}
	if err := loadSkillTestCaches(); err != nil {
		return fmt.Errorf("loading skill test caches: %w", err)
	}

	return nil
}

// Run starts the Discord bot session and blocks until an OS interruption signal is received.
func Run() error {
	// create a Discord session
	session, err := discordgo.New("Bot " + BotToken)
	if err != nil {
		return fmt.Errorf("creating Discord session: %w", err)
	}

	// add an event handler
	session.AddHandler(newMessage)
	session.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent

	// open session
	if err := session.Open(); err != nil {
		return fmt.Errorf("opening Discord session: %w", err)
	}
	// close session, after function termination
	defer session.Close()

	// keep bot running until there is an OS interruption (ctrl + C or SIGTERM)
	fmt.Println("Bot running....")
	signalChannel := make(chan os.Signal, 1)
	signal.Notify(signalChannel, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signalChannel)
	<-signalChannel

	return nil
}

func hasSessionCookie(homeURL *url.URL) bool {
	if client == nil || client.Jar == nil {
		return false
	}
	for _, cookie := range client.Jar.Cookies(homeURL) {
		if cookie.Name == "sessionid" {
			return true
		}
	}
	return false
}

func ensureSession() error {
	homeURLObject, err := url.Parse(HomeURL)
	if err != nil {
		return fmt.Errorf("parsing 101weiqi homepage URL: %w", err)
	}

	if hasSessionCookie(homeURLObject) {
		return nil
	}

	loginMu.Lock()
	defer loginMu.Unlock()

	if hasSessionCookie(homeURLObject) {
		return nil
	}

	// note when new sessions are needed
	log.Println("101weiqi session expired; starting new session")

	if err := login(); err != nil {
		return err
	}

	if !hasSessionCookie(homeURLObject) {
		return errors.New("sessionid cookie not present after login")
	}

	return nil
}

func newMessage(session *discordgo.Session, message *discordgo.MessageCreate) {
	var botUserID string
	if session != nil && session.State != nil && session.State.User != nil {
		botUserID = session.State.User.ID
	}
	handleMessage(session, botUserID, message)
}

func handleMessage(session discordSender, botUserID string, message *discordgo.MessageCreate) {
	if message == nil || message.Author == nil {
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
		if _, err := session.ChannelMessageSend(message.ChannelID, HelpMessage); err != nil {
			log.Println("Error sending help message:", err)
		}
		return
	case "!profile", "!compare":
		if err := ensureSession(); err != nil {
			log.Println("Error refreshing 101weiqi session:", err)
			if _, sendErr := session.ChannelMessageSend(message.ChannelID, "the cookies aren't cookie-ing, please fix me :("); sendErr != nil {
				log.Println("Error sending session failure message:", sendErr)
			}
			return
		}
	default:
		return
	}

	switch fields[0] {
	case "!profile":
		getProfileStats(message, session)
	case "!compare":
		getComparisonStats(message, session)
	}
}
