package main

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"
)

type redumpEntry struct {
	State       string   `json:"state"` // "found" | "miss" | "err" | "pending"
	URL         string   `json:"url,omitempty"`
	Title       string   `json:"title,omitempty"`
	CheckedUnix int64    `json:"checked_unix"`
	TrackSHA1s  []string `json:"-"`
}

var titleRe = regexp.MustCompile(`<title>([^<]+?)\s*-\s*redump\.info\s*</title>`)

type redumpFetcher interface {
	Fetch(hash string) *redumpEntry
}

type redumpFetchFunc func(hash string) *redumpEntry

func (f redumpFetchFunc) Fetch(hash string) *redumpEntry {
	return f(hash)
}

type redumpLookupService struct {
	login     func(username, password string) (redumpFetcher, error)
	anonFetch redumpFetcher
}

func defaultRedumpLookupService() *redumpLookupService {
	return &redumpLookupService{
		login: func(username, password string) (redumpFetcher, error) {
			c := newRedumpClient(defaultRedumpForumBase, defaultRedumpSiteBase)
			if err := c.Login(username, password); err != nil {
				return nil, err
			}
			return c, nil
		},
		anonFetch: redumpFetchFunc(redumpFetch),
	}
}

func redumpFetch(hash string) *redumpEntry {
	return newRedumpClient(defaultRedumpForumBase, defaultRedumpSiteBase).Fetch(hash)
}

func redumpAuthMode(db *sql.DB) string {
	if _, ok := redumpAuthGet(db); ok {
		return "auth"
	}
	return "anon"
}

func redumpCacheKey(hash, authMode string) string {
	return fmt.Sprintf("%s:%s", authMode, hash)
}

func (m *model) clearRedumpMemory() {
	m.redumpMu.Lock()
	defer m.redumpMu.Unlock()
	m.redump = map[string]*redumpEntry{}
}

func (m *model) lookup(hashes []string) {
	svc := m.redumpLookup
	if svc == nil {
		svc = defaultRedumpLookupService()
	}
	svc.lookup(m, hashes)
}

func (s *redumpLookupService) lookup(m *model, hashes []string) {
	auth, hasAuth := redumpAuthGet(m.db)
	displayMode := "anon"
	if hasAuth {
		displayMode = "auth"
	}
	var (
		authFetcher    redumpFetcher
		authLoginErr   error
		authLoginTried bool
	)
	setMemory := func(h string, e *redumpEntry) {
		m.redumpMu.Lock()
		m.redump[redumpCacheKey(h, displayMode)] = e
		m.redumpMu.Unlock()
		if m.invalidate != nil {
			m.invalidate()
		}
	}

	for _, h := range hashes {
		cacheKey := redumpCacheKey(h, displayMode)
		anonCached, anonOK := redumpGet(m.db, h, "anon")
		if anonOK && (anonCached.State == "found" || !hasAuth) {
			setMemory(h, anonCached)
			continue
		}
		if hasAuth {
			if authCached, authOK := redumpGet(m.db, h, "auth"); authOK {
				setMemory(h, authCached)
				continue
			}
		}

		m.redumpMu.Lock()
		if existing, ok := m.redump[cacheKey]; ok && existing != nil && existing.State != "" && existing.State != "pending" {
			m.redumpMu.Unlock()
			continue
		}
		m.redump[cacheKey] = &redumpEntry{State: "pending"}
		m.redumpMu.Unlock()
		if m.invalidate != nil {
			m.invalidate()
		}

		if !(anonOK && anonCached.State == "miss") && s.anonFetch != nil {
			e := s.anonFetch.Fetch(h)
			redumpPut(m.db, h, "anon", e)
			if e != nil && e.State == "found" {
				setMemory(h, e)
				cacheRedumpDiscPageMatches(m, hashes, "anon", displayMode, e)
				continue
			}
			if !hasAuth || e == nil || e.State == "err" {
				if e == nil {
					e = &redumpEntry{State: "err", CheckedUnix: time.Now().Unix()}
				}
				setMemory(h, e)
				continue
			}
		}

		if hasAuth {
			if !authLoginTried {
				if s.login == nil {
					authLoginErr = errors.New("redump login unavailable")
				} else {
					authFetcher, authLoginErr = s.login(auth.Username, auth.Password)
				}
				authLoginTried = true
			}
			var e *redumpEntry
			if authLoginErr != nil || authFetcher == nil {
				e = &redumpEntry{State: "err", CheckedUnix: time.Now().Unix()}
			} else {
				e = authFetcher.Fetch(h)
			}
			redumpPut(m.db, h, "auth", e)
			setMemory(h, e)
			cacheRedumpDiscPageMatches(m, hashes, "auth", displayMode, e)
			continue
		}

		setMemory(h, &redumpEntry{State: "err", CheckedUnix: time.Now().Unix()})
	}
}

func cacheRedumpDiscPageMatches(m *model, hashes []string, dbAuthMode, memAuthMode string, e *redumpEntry) {
	if m == nil || e == nil || e.State != "found" || len(e.TrackSHA1s) == 0 {
		return
	}
	pageHashes := map[string]bool{}
	for _, h := range e.TrackSHA1s {
		pageHashes[h] = true
	}
	for _, h := range hashes {
		if !pageHashes[h] {
			continue
		}
		related := &redumpEntry{
			State:       e.State,
			URL:         e.URL,
			Title:       e.Title,
			CheckedUnix: e.CheckedUnix,
			TrackSHA1s:  e.TrackSHA1s,
		}
		redumpPut(m.db, h, dbAuthMode, related)
		m.redumpMu.Lock()
		m.redump[redumpCacheKey(h, memAuthMode)] = related
		m.redumpMu.Unlock()
	}
}
