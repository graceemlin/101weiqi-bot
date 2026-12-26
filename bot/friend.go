package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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

func (b *Bot) friend(ctx context.Context, action ActionType, username, targetUserID string) error {
	for attempt := range 2 {
		epoch := b.sessionEpoch.Load()
		b.sessionRWMu.RLock()
		page, err := b.fetchProfilePage(ctx, username)
		if err == nil {
			err = b.friendWithCSRF(ctx, action, username, targetUserID, page)
		}
		b.sessionRWMu.RUnlock()
		if err == nil {
			return nil
		}
		if attempt == 0 && errors.Is(err, errSessionExpired) && b.client != nil && b.client.Jar != nil {
			if refreshErr := b.refreshSession(ctx, epoch); refreshErr != nil {
				return fmt.Errorf("%w: %w", err, refreshErr)
			}
			continue
		}
		return err
	}
	return errSessionExpired
}

func (b *Bot) friendWithCSRF(ctx context.Context, action ActionType, username, targetUserID string, page profilePage) error {
	if b.client == nil {
		return errors.New("HTTP client is not initialized")
	}
	if page.csrfToken == "" {
		return fmt.Errorf("csrftoken not found on %s's profile page", username)
	}
	if !page.hasCSRFMiddlewareToken {
		return fmt.Errorf("could not parse csrfmiddlewaretoken on %s's profile page", username)
	}

	// create form data for POST
	formData := url.Values{
		"userid":              {targetUserID},
		"attion":              {strconv.Itoa(int(action))},
		"csrfmiddlewaretoken": {page.csrfMiddlewareToken},
	}

	// construct friend POST request
	friendRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.AttentionURL, strings.NewReader(formData.Encode()))
	if err != nil {
		return fmt.Errorf("creating friend POST request: %w", err)
	}

	friendRequest.Header.Set("Accept-Language", "en-US,en;q=0.9")
	friendRequest.Header.Set("Cache-Control", "no-cache")
	friendRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	if origin := originForURL(b.cfg.AttentionURL); origin != "" {
		friendRequest.Header.Set("Origin", origin)
		friendRequest.Header.Set("Referer", origin+"/")
	}
	friendRequest.Header.Set("Pragma", "no-cache")
	friendRequest.Header.Set("Priority", "u=1, i")
	friendRequest.Header.Set("Sec-Fetch-Mode", "cors")
	friendRequest.Header.Set("Sec-Fetch-Site", "same-origin")
	friendRequest.Header.Set("X-Requested-With", "XMLHttpRequest")

	// send friend POST request
	postResponse, err := b.client.Do(friendRequest)
	if err != nil {
		if postResponse != nil && postResponse.Body != nil {
			postResponse.Body.Close()
		}
		return fmt.Errorf("friend POST request failed: %w", err)
	}
	defer postResponse.Body.Close()

	if isSessionExpiredStatus(postResponse.StatusCode) {
		drainBody(postResponse.Body)
		return fmt.Errorf("%w: friend POST request returned status %s", errSessionExpired, formatHTTPStatus(postResponse.StatusCode, postResponse.Status))
	}
	if postResponse.StatusCode < 200 || postResponse.StatusCode >= 300 {
		drainBody(postResponse.Body)
		return fmt.Errorf("friend POST request returned status %s", formatHTTPStatus(postResponse.StatusCode, postResponse.Status))
	}
	if b.isLoginRedirect(postResponse) {
		drainBody(postResponse.Body)
		return fmt.Errorf("%w: friend POST request redirected to login page %s", errSessionExpired, postResponse.Request.URL.Path)
	}

	body, err := readBodyLimited(postResponse.Body, maxFriendBodyBytes)
	if err != nil {
		return fmt.Errorf("reading friend POST response: %w", err)
	}
	if b.isHTMLLoginPage(postResponse, body) {
		return fmt.Errorf("%w: friend POST request returned HTML login page", errSessionExpired)
	}

	if action == ActionAddFriend {
		fmt.Printf("Successfully friended %q!\n", username)
	} else {
		fmt.Printf("Successfully unfriended %q!\n", username)
	}

	return nil
}
