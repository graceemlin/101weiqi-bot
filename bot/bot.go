package bot

import (
	"fmt"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"strings"

	"github.com/bwmarrin/discordgo"
)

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

	client *http.Client
)

// Init initializes the HTTP client with a cookie jar, logs in to 101weiqi, and loads caches.
func Init() {
	// create a cookiejar to store cookies
	jar, err := cookiejar.New(nil)
	if err != nil {
		log.Fatal("Error creating cookiejar:", err)
	}

	// set Jar field of Client struct to newly created cookiejar
	client = &http.Client{
		Jar: jar,
	}

	// initial 101weiqi login
	login()

	// initialize cache, populate cache
	cachedFriendsMap = make(map[string]string)
	loadFriendCache()

	// initialize skill test caches, populate caches
	skillTestCaches = make(map[int]string)
	if err := os.MkdirAll(CacheDir, 0o755); err != nil {
		log.Fatal("Error creating cache directory:", err)
	}
	loadSkillTestCaches()
}

// Run starts the Discord bot session and blocks until an OS interruption signal is received.
func Run() {
	// create a Discord session
	session, err := discordgo.New("Bot " + BotToken)
	if err != nil {
		log.Fatal("Error creating session:", err)
	}

	// add an event handler
	session.AddHandler(newMessage)
	session.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent

	// open session
	if err := session.Open(); err != nil {
		log.Fatal("Error opening session:", err)
	}
	// close session, after function termination
	defer session.Close()

	// keep bot running until there is an OS interruption (ctrl + C)
	fmt.Println("Bot running....")
	signalChannel := make(chan os.Signal, 1)
	signal.Notify(signalChannel, os.Interrupt)
	<-signalChannel
}

func newMessage(session *discordgo.Session, message *discordgo.MessageCreate) {
	// prevent bot from responding to its own message
	if session.State != nil && session.State.User != nil && message.Author.ID == session.State.User.ID {
		return
	}

	// parse home URL for cookie checks
	homeURLObject, err := url.Parse(HomeURL)
	if err != nil {
		log.Fatal("Error creating 101weiqi homepage URL object", err)
	}

	// check for an active 101weiqi session
	cookies := client.Jar.Cookies(homeURLObject)
	sessionActive := false
	for _, cookie := range cookies {
		if cookie.Name == "sessionid" {
			sessionActive = true
			break
		}
	}

	// restart 101weiqi session if needed
	if !sessionActive {
		// note when new sessions are needed
		fmt.Println("new session")

		// login to 101weiqi
		login()

		// verify 101weiqi login success
		cookies = client.Jar.Cookies(homeURLObject)
		loginSuccessful := false
		for _, cookie := range cookies {
			if cookie.Name == "sessionid" {
				loginSuccessful = true
				break
			}
		}

		// if 101weiqi login is unsuccessful, terminate
		if !loginSuccessful {
			session.ChannelMessageSend(message.ChannelID, "the cookies aren't cookie-ing, please fix me :(")
			log.Fatal(nil)
		}
	}

	switch {
	case strings.HasPrefix(message.Content, "!profile"):
		getProfileStats(message, session)
	case strings.HasPrefix(message.Content, "!compare"):
		getComparisonStats(message, session)
	case strings.HasPrefix(message.Content, "!help"):
		session.ChannelMessageSend(message.ChannelID, HelpMessage)
	}
}
