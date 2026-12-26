package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

func (b *Bot) login(ctx context.Context) error {
	b.loginMu.Lock()
	defer b.loginMu.Unlock()
	return b.loginLocked(ctx)
}

// loginLocked authenticates while holding loginMu.
// Callers must not hold sessionRWMu.
func (b *Bot) loginLocked(ctx context.Context) error {
	now := b.currentTime()
	if !b.loginBlockedUntil.IsZero() && now.Before(b.loginBlockedUntil) {
		remaining := b.loginBlockedUntil.Sub(now).Round(time.Second)
		if remaining <= 0 {
			remaining = time.Second
		}
		return fmt.Errorf("101weiqi login cooling down for %v after previous failure", remaining)
	}

	sessionCookie, err := b.executeLogin(ctx)
	if err != nil {
		b.loginFailures++
		if cooldown := b.loginFailureCooldown(b.loginFailures); cooldown > 0 {
			b.loginBlockedUntil = b.currentTime().Add(cooldown)
		}
		return err
	}

	b.loginFailures = 0
	b.loginBlockedUntil = time.Time{}
	b.sessionCookieDomain = sessionCookie.Domain
	b.sessionCookiePath = sessionCookie.Path
	b.sessionEpoch.Add(1)

	log.Println("Successfully logged in!")
	return nil
}

func (b *Bot) executeLogin(ctx context.Context) (*http.Cookie, error) {
	if b.client == nil {
		return nil, errors.New("HTTP client is not initialized")
	}

	b.sessionRWMu.Lock()
	defer b.sessionRWMu.Unlock()

	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, b.cfg.LoginURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating login GET request: %w", err)
	}

	// GET login page
	response, err := b.client.Do(getReq)
	if err != nil {
		return nil, fmt.Errorf("fetching login page: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		drainBody(response.Body)
		return nil, fmt.Errorf("login page returned status %s", formatHTTPStatus(response.StatusCode, response.Status))
	}

	// find csrftoken
	csrfToken := b.findCookieValue(response, "csrftoken")
	if csrfToken == "" {
		drainBody(response.Body)
		return nil, errors.New("csrftoken not found on the login page")
	}

	body, err := readBodyLimited(response.Body, maxLoginBodyBytes)
	if err != nil {
		return nil, fmt.Errorf("reading login page: %w", err)
	}

	// parse login page HTML
	htmlDocument, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("parsing login HTML: %w", err)
	}

	// extract the csrfmiddlewaretoken
	csrfMiddlewareToken, found := htmlDocument.Find("[name=csrfmiddlewaretoken]").Attr("value")
	if !found {
		return nil, errors.New("could not find csrfmiddlewaretoken on login page")
	}

	// create form data for login POST
	formData := url.Values{
		"csrfmiddlewaretoken": {csrfMiddlewareToken},
		"username":            {b.cfg.Username},
		"password":            {b.cfg.Password},
	}

	// construct login POST request
	loginRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.LoginWQURL, strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, fmt.Errorf("creating login POST request: %w", err)
	}

	loginRequest.Header.Set("Accept", "application/json, text/plain, */*")
	loginRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin := originForURL(b.cfg.LoginURL); origin != "" {
		loginRequest.Header.Set("Origin", origin)
	}
	if b.cfg.LoginURL != "" {
		loginRequest.Header.Set("Referer", b.cfg.LoginURL)
	}
	loginRequest.Header.Set("X-Requested-With", "XMLHttpRequest")

	// send login POST request
	loginResponse, err := b.client.Do(loginRequest)
	if err != nil {
		return nil, fmt.Errorf("login POST request failed: %w", err)
	}
	defer loginResponse.Body.Close()
	drainBody(loginResponse.Body)

	if loginResponse.StatusCode < 200 || loginResponse.StatusCode >= 300 {
		return nil, fmt.Errorf("login POST request returned status %s", formatHTTPStatus(loginResponse.StatusCode, loginResponse.Status))
	}

	sessionCookie := responseChainCookie(loginResponse, "sessionid")
	if sessionCookie == nil {
		return nil, errors.New("failed to login: sessionid cookie not received (possible throttle on POSTs from this account)")
	}

	return sessionCookie, nil
}
