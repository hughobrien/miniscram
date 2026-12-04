package main

import (
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	defaultRedumpForumBase = "https://forum.redump.info"
	defaultRedumpSiteBase  = "https://redump.info"
)

type redumpClient struct {
	forumBase  string
	siteBase   string
	loginDelay time.Duration
	http       *http.Client
}

var (
	creationTimeRe = regexp.MustCompile(`name="creation_time"\s+value="([^"]+)"`)
	formTokenRe    = regexp.MustCompile(`name="form_token"\s+value="([^"]+)"`)
	sidRe          = regexp.MustCompile(`name="sid"\s+value="([^"]+)"`)
	redirectRe     = regexp.MustCompile(`name="redirect"\s+value="([^"]+)"`)
	sha1HexRe      = regexp.MustCompile(`\b[0-9a-fA-F]{40}\b`)
)

func newRedumpClient(forumBase, siteBase string) *redumpClient {
	jar, _ := cookiejar.New(nil)
	return &redumpClient{
		forumBase:  strings.TrimRight(forumBase, "/"),
		siteBase:   strings.TrimRight(siteBase, "/"),
		loginDelay: 2 * time.Second,
		http: &http.Client{
			Timeout: 15 * time.Second,
			Jar:     jar,
		},
	}
}

func parseRedumpLoginForm(body string) (creationTime, formToken, sid, redirect string, ok bool) {
	ct := creationTimeRe.FindStringSubmatch(body)
	ft := formTokenRe.FindStringSubmatch(body)
	s := sidRe.FindStringSubmatch(body)
	reds := redirectRe.FindAllStringSubmatch(body, -1)
	if len(ct) < 2 || len(ft) < 2 || len(s) < 2 || len(reds) == 0 || len(reds[len(reds)-1]) < 2 {
		return "", "", "", "", false
	}
	return ct[1], ft[1], s[1], html.UnescapeString(reds[len(reds)-1][1]), true
}

func (c *redumpClient) hasSessionCookie() bool {
	if c.http == nil || c.http.Jar == nil {
		return false
	}
	u, err := url.Parse(c.siteBase + "/")
	if err != nil {
		return false
	}
	for _, ck := range c.http.Jar.Cookies(u) {
		if ck.Name == "session_id" && ck.Value != "" {
			return true
		}
	}
	return false
}

func parseRedumpDiscSHA1s(body string) []string {
	matches := sha1HexRe.FindAllString(body, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, match := range matches {
		h := strings.ToLower(match)
		if seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

func (c *redumpClient) Login(username, password string) error {
	loginReq, err := http.NewRequest(http.MethodGet, c.siteBase+"/login", nil)
	if err != nil {
		return err
	}
	loginReq.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(loginReq)
	if err != nil {
		return err
	}
	loginBodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("redump login page returned HTTP %d", resp.StatusCode)
	}
	creationTime, formToken, sid, redirect, ok := parseRedumpLoginForm(string(loginBodyBytes))
	if !ok {
		return errors.New("redump login form fields not found")
	}
	if c.loginDelay > 0 {
		time.Sleep(c.loginDelay)
	}

	form := url.Values{}
	form.Set("username", username)
	form.Set("password", password)
	form.Set("creation_time", creationTime)
	form.Set("form_token", formToken)
	form.Set("sid", sid)
	form.Set("redirect", redirect)
	form.Set("login", "Login")

	req, err := http.NewRequest(http.MethodPost, c.forumBase+"/ucp.php?mode=login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", userAgent)
	resp, err = c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(resp.Body)
	body := string(bodyBytes)
	if resp.StatusCode >= 400 {
		return errors.New("redump login rejected")
	}
	final := resp.Request.URL.String()
	if !strings.HasPrefix(final, c.siteBase) || strings.HasPrefix(final, c.siteBase+"/login") || strings.Contains(final, "/ucp.php") {
		return errors.New("redump login rejected")
	}
	if !c.hasSessionCookie() && !strings.Contains(strings.ToLower(body), "logout") {
		return errors.New("redump login rejected")
	}
	return nil
}

func (c *redumpClient) Fetch(hash string) *redumpEntry {
	now := time.Now().Unix()
	req, err := http.NewRequest("GET", c.siteBase+"/discs?q="+url.QueryEscape(hash), nil)
	if err != nil {
		return &redumpEntry{State: "err", CheckedUnix: now}
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return &redumpEntry{State: "err", CheckedUnix: now}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return &redumpEntry{State: "err", CheckedUnix: now}
	}
	final := resp.Request.URL.String()
	if !strings.Contains(final, "/disc/") {
		return &redumpEntry{State: "miss", CheckedUnix: now}
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	body := string(bodyBytes)
	title := ""
	if m := titleRe.FindStringSubmatch(body); len(m) > 1 {
		title = html.UnescapeString(strings.TrimSpace(m[1]))
	}
	return &redumpEntry{
		State:       "found",
		URL:         final,
		Title:       title,
		CheckedUnix: now,
		TrackSHA1s:  parseRedumpDiscSHA1s(body),
	}
}
