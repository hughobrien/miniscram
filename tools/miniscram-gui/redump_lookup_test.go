package main

import (
	"testing"
	"time"
)

func TestLookupUsesAuthenticatedCacheWhenCredentialsExist(t *testing.T) {
	db := newMemoryDB(t)
	username, password := redumpTestCreds(t)
	const hash = "deadbeef"
	redumpPut(db, hash, "anon", &redumpEntry{State: "miss", CheckedUnix: time.Now().Unix()})
	redumpPut(db, hash, "auth", &redumpEntry{
		State:       "found",
		URL:         "https://redump.info/disc/47784",
		Title:       "Fallout 4: Featured Music Selections",
		CheckedUnix: time.Now().Unix(),
	})
	redumpAuthPut(db, username, password)

	m := &model{db: db, redump: map[string]*redumpEntry{}}
	m.lookup([]string{hash})

	got := m.redump[redumpCacheKey(hash, "auth")]
	if got == nil {
		t.Fatal("authenticated memory cache entry is nil")
	}
	if got.State != "found" {
		t.Fatalf("State = %q, want found", got.State)
	}
	if got.Title != "Fallout 4: Featured Music Selections" {
		t.Errorf("Title = %q", got.Title)
	}
}

func TestLookupSkipsLoginWhenPublicDiscFoundAnonymously(t *testing.T) {
	db := newMemoryDB(t)
	username, password := redumpTestCreds(t)
	redumpAuthPut(db, username, password)

	hashes := []string{"sha1-track-1", "sha1-track-2"}
	m := &model{
		db:     db,
		redump: map[string]*redumpEntry{},
		redumpLookup: &redumpLookupService{
			anonFetch: redumpFetchFunc(func(h string) *redumpEntry {
				return &redumpEntry{
					State:       "found",
					URL:         "https://redump.info/disc/25966",
					Title:       "Half-Life",
					CheckedUnix: time.Now().Unix(),
					TrackSHA1s:  hashes,
				}
			}),
			login: func(username, password string) (redumpFetcher, error) {
				t.Fatal("login should not be called when anonymous lookup succeeds")
				return nil, nil
			},
		},
	}

	m.lookup(hashes)

	for _, h := range hashes {
		got := m.redump[redumpCacheKey(h, "auth")]
		if got == nil || got.State != "found" || got.URL != "https://redump.info/disc/25966" {
			t.Fatalf("memory entry for %s = %+v, want found", h, got)
		}
		dbAnon, ok := redumpGet(db, h, "anon")
		if !ok || dbAnon.State != "found" {
			t.Fatalf("db anon entry for %s = %+v (ok=%v), want found", h, dbAnon, ok)
		}
	}
}

func TestLookupUsesCachedAnonFoundWithoutLoginOrFetch(t *testing.T) {
	db := newMemoryDB(t)
	username, password := redumpTestCreds(t)
	redumpAuthPut(db, username, password)

	const hash = "public-cached"
	redumpPut(db, hash, "anon", &redumpEntry{
		State:       "found",
		URL:         "https://redump.info/disc/25966",
		Title:       "Half-Life",
		CheckedUnix: time.Now().Unix(),
	})

	m := &model{
		db:     db,
		redump: map[string]*redumpEntry{},
		redumpLookup: &redumpLookupService{
			anonFetch: redumpFetchFunc(func(h string) *redumpEntry {
				t.Fatalf("anonFetch called for cached anon hit %s", h)
				return nil
			}),
			login: func(username, password string) (redumpFetcher, error) {
				t.Fatal("login called for cached anon hit")
				return nil, nil
			},
		},
	}

	m.lookup([]string{hash})

	got := m.redump[redumpCacheKey(hash, "auth")]
	if got == nil || got.State != "found" || got.Title != "Half-Life" {
		t.Fatalf("entry = %+v, want Half-Life", got)
	}
}

func TestLookupFallsBackToAuthenticatedFetchOnAnonMiss(t *testing.T) {
	db := newMemoryDB(t)
	username, password := redumpTestCreds(t)
	const hash = "deadbeef"
	redumpAuthPut(db, username, password)

	var anonFetched, authFetched []string
	loginCount := 0
	m := &model{
		db: db,
		redump: map[string]*redumpEntry{
			redumpCacheKey(hash, "anon"): {State: "miss", CheckedUnix: time.Now().Unix()},
		},
		redumpLookup: &redumpLookupService{
			anonFetch: redumpFetchFunc(func(h string) *redumpEntry {
				anonFetched = append(anonFetched, h)
				return &redumpEntry{State: "miss", CheckedUnix: time.Now().Unix()}
			}),
			login: func(username, password string) (redumpFetcher, error) {
				loginCount++
				return redumpFetchFunc(func(h string) *redumpEntry {
					authFetched = append(authFetched, h)
					return &redumpEntry{
						State:       "found",
						URL:         "https://redump.info/disc/47784",
						Title:       "Fallout 4: Featured Music Selections",
						CheckedUnix: time.Now().Unix(),
					}
				}), nil
			},
		},
	}

	m.lookup([]string{hash})

	if len(anonFetched) != 1 || anonFetched[0] != hash {
		t.Fatalf("anonFetched = %v, want [%s]", anonFetched, hash)
	}
	if loginCount != 1 {
		t.Fatalf("loginCount = %d, want 1", loginCount)
	}
	if len(authFetched) != 1 || authFetched[0] != hash {
		t.Fatalf("authFetched = %v, want [%s]", authFetched, hash)
	}
	got := m.redump[redumpCacheKey(hash, "auth")]
	if got == nil || got.State != "found" {
		t.Fatalf("authenticated memory cache entry = %+v, want found", got)
	}
	dbAnon, ok := redumpGet(db, hash, "anon")
	if !ok || dbAnon.State != "miss" {
		t.Fatalf("db anon entry = %+v (ok=%v), want miss", dbAnon, ok)
	}
}

func TestLookupSkipsRedundantAnonFetchWhenAnonMissCached(t *testing.T) {
	db := newMemoryDB(t)
	username, password := redumpTestCreds(t)
	const hash = "deadbeef"
	redumpAuthPut(db, username, password)
	redumpPut(db, hash, "anon", &redumpEntry{State: "miss", CheckedUnix: time.Now().Unix()})

	var authFetched []string
	m := &model{
		db:     db,
		redump: map[string]*redumpEntry{},
		redumpLookup: &redumpLookupService{
			anonFetch: redumpFetchFunc(func(h string) *redumpEntry {
				t.Fatalf("anonFetch should not be called when anon miss is already cached for %s", h)
				return nil
			}),
			login: func(username, password string) (redumpFetcher, error) {
				return redumpFetchFunc(func(h string) *redumpEntry {
					authFetched = append(authFetched, h)
					return &redumpEntry{
						State:       "found",
						URL:         "https://redump.info/disc/47784",
						Title:       "Fallout 4: Featured Music Selections",
						CheckedUnix: time.Now().Unix(),
					}
				}), nil
			},
		},
	}

	m.lookup([]string{hash})

	if len(authFetched) != 1 || authFetched[0] != hash {
		t.Fatalf("authFetched = %v, want [%s]", authFetched, hash)
	}
	if got := m.redump[redumpCacheKey(hash, "auth")]; got == nil || got.State != "found" {
		t.Fatalf("entry = %+v, want found", got)
	}
}

func TestLookupUsesFoundDiscPageForSiblingTrackHashes(t *testing.T) {
	db := newMemoryDB(t)
	username, password := redumpTestCreds(t)
	redumpAuthPut(db, username, password)

	hashes := []string{"sha1-track-1", "sha1-track-2", "sha1-track-3", "sha1-unmatched"}
	var fetched []string
	m := &model{
		db:     db,
		redump: map[string]*redumpEntry{},
		redumpLookup: &redumpLookupService{
			login: func(username, password string) (redumpFetcher, error) {
				return redumpFetchFunc(func(h string) *redumpEntry {
					fetched = append(fetched, h)
					if h == "sha1-track-1" {
						return &redumpEntry{
							State:       "found",
							URL:         "https://redump.info/disc/133604",
							Title:       "Tetris",
							CheckedUnix: time.Now().Unix(),
							TrackSHA1s:  []string{"sha1-track-1", "sha1-track-2", "sha1-track-3"},
						}
					}
					return &redumpEntry{State: "miss", CheckedUnix: time.Now().Unix()}
				}), nil
			},
		},
	}

	m.lookup(hashes)

	wantFetched := []string{"sha1-track-1", "sha1-unmatched"}
	if len(fetched) != len(wantFetched) {
		t.Fatalf("fetched = %v, want %v", fetched, wantFetched)
	}
	for i := range wantFetched {
		if fetched[i] != wantFetched[i] {
			t.Fatalf("fetched = %v, want %v", fetched, wantFetched)
		}
	}
	for _, h := range hashes[:3] {
		got := m.redump[redumpCacheKey(h, "auth")]
		if got == nil || got.State != "found" || got.URL != "https://redump.info/disc/133604" {
			t.Fatalf("%s entry = %+v, want found disc 133604", h, got)
		}
	}
	got := m.redump[redumpCacheKey("sha1-unmatched", "auth")]
	if got == nil || got.State != "miss" {
		t.Fatalf("unmatched entry = %+v, want miss", got)
	}
}
