package service

import (
	"sync"
	"time"
)

// totpWindow is the lifetime of a used-token entry.
// pquerna/otp totp.Validate uses Skew:1 (current ±1 period × 30s = 90s total window).
const totpWindow = 90 * time.Second

type TOTPReplayCache struct {
	mu      sync.Mutex
	entries map[string]time.Time // "userID:token" -> usedAt
}

func NewTOTPReplayCache() *TOTPReplayCache {
	c := &TOTPReplayCache{entries: make(map[string]time.Time)}
	go c.runCleanup()
	return c
}

func (c *TOTPReplayCache) key(userID, token string) string {
	return userID + ":" + token
}

// tryUse records token as used for userID and reports true, or reports false
// when it was already used within the window. The check and the record are
// one step under the lock, so of two requests with the same token only one
// gets true. Call it only after the token was validated, so a wrong token
// never uses up a right one.
func (c *TOTPReplayCache) tryUse(userID, token string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := c.key(userID, token)
	if usedAt, ok := c.entries[k]; ok && time.Since(usedAt) <= totpWindow {
		return false
	}
	c.entries[k] = time.Now()
	return true
}

func (c *TOTPReplayCache) runCleanup() {
	ticker := time.NewTicker(totpWindow)
	defer ticker.Stop()
	for range ticker.C {
		c.mu.Lock()
		now := time.Now()
		for k, usedAt := range c.entries {
			if now.Sub(usedAt) > totpWindow {
				delete(c.entries, k)
			}
		}
		c.mu.Unlock()
	}
}
