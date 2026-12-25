package bot

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// ActionType defines friend operations on 101weiqi.
type ActionType int

const (
	// ActionUnfriend removes a user from the 101weiqi friends list.
	ActionUnfriend ActionType = iota
	// ActionAddFriend adds a user to the 101weiqi friends list.
	ActionAddFriend
)

func (b *Bot) profileURLFor(username string) string {
	base := b.cfg.ProfileURL
	if base == "" {
		base = defaultProfileURL
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return base + url.PathEscape(username) + "/"
}

func (b *Bot) findCookieValue(resp *http.Response, name string) string {
	for _, cookie := range resp.Cookies() {
		if cookie.Name == name {
			return cookie.Value
		}
	}
	if b.client != nil && b.client.Jar != nil && resp.Request != nil && resp.Request.URL != nil {
		for _, cookie := range b.client.Jar.Cookies(resp.Request.URL) {
			if cookie.Name == name {
				return cookie.Value
			}
		}
	}
	return ""
}

func (b *Bot) friend(action ActionType, username, targetUserID string) error {
	if b.client == nil {
		return errors.New("HTTP client is not initialized")
	}

	// construct friend URL
	friendURL := b.profileURLFor(username)

	// GET friend profile
	response, err := b.client.Get(friendURL)
	if err != nil {
		return fmt.Errorf("fetching profile page for %s: %w", username, err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, response.Body)
		return fmt.Errorf("profile page for %s returned status %d %s", username, response.StatusCode, response.Status)
	}

	// find csrftoken
	csrfToken := b.findCookieValue(response, "csrftoken")
	if csrfToken == "" {
		return fmt.Errorf("csrftoken not found on %s's profile page", username)
	}

	// parse friend profile HTML
	htmlDocument, err := goquery.NewDocumentFromReader(response.Body)
	if err != nil {
		return fmt.Errorf("parsing profile HTML for %s: %w", username, err)
	}

	// extract the csrfmiddlewaretoken
	csrfMiddlewareToken, found := htmlDocument.Find("[name=csrfmiddlewaretoken]").Attr("value")
	if !found {
		return fmt.Errorf("could not parse csrfmiddlewaretoken on %s's profile page", username)
	}

	// create form data for POST
	formData := url.Values{
		"userid":              {targetUserID},
		"attion":              {strconv.Itoa(int(action))},
		"csrfmiddlewaretoken": {csrfMiddlewareToken},
	}

	// construct friend POST request
	friendRequest, err := http.NewRequest(http.MethodPost, b.cfg.AttentionURL, strings.NewReader(formData.Encode()))
	if err != nil {
		return fmt.Errorf("creating friend POST request: %w", err)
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
	postResponse, err := b.client.Do(friendRequest)
	if err != nil {
		return fmt.Errorf("friend POST request failed: %w", err)
	}
	defer postResponse.Body.Close()
	_, _ = io.Copy(io.Discard, postResponse.Body)

	if postResponse.StatusCode < 200 || postResponse.StatusCode >= 300 {
		return fmt.Errorf("friend POST request returned status %d %s", postResponse.StatusCode, postResponse.Status)
	}

	if action == ActionAddFriend {
		fmt.Printf("Successfully friended %s!\n", username)
	} else {
		fmt.Printf("Successfully unfriended %s!\n", username)
	}

	return nil
}
