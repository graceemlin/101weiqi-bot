package bot

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/bwmarrin/discordgo"
)

// AttentionURL is the 101weiqi friend request endpoint URL.
var AttentionURL string

// ActionType defines friend operations on 101weiqi.
type ActionType int

const (
	ActionUnfriend ActionType = iota
	ActionAddFriend
)

func friend(action ActionType, username, targetUserID string, message *discordgo.MessageCreate, session *discordgo.Session) {
	// construct friend URL
	encodedUser := url.PathEscape(username)
	friendURL := fmt.Sprintf("https://www.101weiqi.com/u/%s/", encodedUser)

	// GET friend profile
	response, err := client.Get(friendURL)
	if err != nil {
		log.Fatal("Error fetching login page:", err)
	}
	defer response.Body.Close()

	if response.StatusCode != 200 {
		log.Fatalf("Status code error: %d %s", response.StatusCode, response.Status)
	}

	// find csrftoken
	var csrfToken string
	for _, cookie := range response.Cookies() {
		if cookie.Name == "csrftoken" {
			csrfToken = cookie.Value
		}
	}

	if csrfToken == "" {
		log.Fatal("csrftoken not found on friend's profile page", nil)
	}

	// parse friend profile HTML
	htmlDocument, err := goquery.NewDocumentFromReader(response.Body)
	if err != nil {
		log.Fatal("Error parsing HTML:", err)
	}

	// extract the csrfmiddlewaretoken
	csrfMiddlewareToken, found := htmlDocument.Find("[name=csrfmiddlewaretoken]").Attr("value")
	if !found {
		log.Fatal("Could not parse csrfmiddlewaretoken.", nil)
	}

	// create form data for POST
	formData := url.Values{
		"userid":              {targetUserID},
		"attion":              {string(rune(action + '0'))},
		"csrfmiddlewaretoken": {csrfMiddlewareToken},
	}

	// construct friend POST request
	friendRequest, err := http.NewRequest(http.MethodPost, AttentionURL, strings.NewReader(formData.Encode()))
	if err != nil {
		log.Fatal("Error creating friend POST request:", err)
	}

	friendRequest.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	friendRequest.Header.Set("Accept-Language", "en-US,en;q=0.9")
	friendRequest.Header.Set("Cache-Control", "no-cache")
	friendRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	friendRequest.Header.Set("Origin", "https://www.101weiqi.com")
	friendRequest.Header.Set("Referer", "https://www.101weiqi.com/")
	friendRequest.Header.Set("Pragma", "no-cache")
	friendRequest.Header.Set("Priority", "u=1, i")
	friendRequest.Header.Set("Sec-Fetch-Mode", "cors")
	friendRequest.Header.Set("Sec-Fetch-Site", "same-origin")
	friendRequest.Header.Set("X-Requested-With", "XMLHttpRequest")

	// send friend POST request
	postResponse, err := client.Do(friendRequest)
	if err != nil {
		log.Fatal("Friend POST request failed.")
	} else {
		if action == ActionAddFriend {
			fmt.Printf("Successfully friended %s!\n", username)
		} else {
			fmt.Printf("Successfully unfriended! %s\n", username)
		}
	}
	defer postResponse.Body.Close()
}
