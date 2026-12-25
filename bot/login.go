package bot

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

func (b *Bot) login() error {
	if b.client == nil {
		return errors.New("HTTP client is not initialized")
	}

	// GET login page
	response, err := b.client.Get(b.cfg.LoginURL)
	if err != nil {
		return fmt.Errorf("fetching login page: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		drainBody(response.Body)
		return fmt.Errorf("login page returned status %d %s", response.StatusCode, response.Status)
	}

	// find csrftoken
	csrfToken := b.findCookieValue(response, "csrftoken")
	if csrfToken == "" {
		drainBody(response.Body)
		return errors.New("csrftoken not found on the login page")
	}

	body, err := readBodyLimited(response.Body, maxLoginBodyBytes)
	if err != nil {
		return fmt.Errorf("reading login page: %w", err)
	}

	// parse login page HTML
	htmlDocument, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("parsing login HTML: %w", err)
	}

	// extract the csrfmiddlewaretoken
	csrfMiddlewareToken, found := htmlDocument.Find("[name=csrfmiddlewaretoken]").Attr("value")
	if !found {
		return errors.New("could not find csrfmiddlewaretoken on login page")
	}

	// create form data for login POST
	formData := url.Values{
		"csrfmiddlewaretoken": {csrfMiddlewareToken},
		"username":            {b.cfg.Username},
		"password":            {b.cfg.Password},
	}

	// construct login POST request
	loginRequest, err := http.NewRequest(http.MethodPost, b.cfg.LoginWQURL, strings.NewReader(formData.Encode()))
	if err != nil {
		return fmt.Errorf("creating login POST request: %w", err)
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
		return fmt.Errorf("login POST request failed: %w", err)
	}
	defer loginResponse.Body.Close()
	drainBody(loginResponse.Body)

	if b.findCookieValue(loginResponse, "sessionid") == "" {
		return errors.New("failed to login: sessionid cookie not received (possible throttle on POSTs from this account)")
	}

	fmt.Println("Successfully logged in!")
	return nil
}
