package api

import (
	"context"
	"sync"
	"time"

	"stockexchange/internal/history"
)

const maxCachedSessions = 10_000

// sessionCache remembers who recent login tokens belong to. Without it every
// request asks SQLite, which cost more than everything else about an order.
//
// This is safe because the one server process is the only thing that ever
// ends a session.
type sessionCache struct {
	db *history.DB

	mu      sync.RWMutex
	users   map[string]cachedUser
	logouts uint64
}

type cachedUser struct {
	user  history.User
	until time.Time
}

func newSessionCache(db *history.DB) *sessionCache {
	return &sessionCache{db: db, users: map[string]cachedUser{}}
}

func (c *sessionCache) get(ctx context.Context, hash []byte) (history.User, error) {
	c.mu.RLock()
	found, ok := c.users[string(hash)]
	logouts := c.logouts
	c.mu.RUnlock()
	if ok && time.Now().Before(found.until) {
		return found.user, nil
	}
	u, expires, err := c.db.UserBySession(ctx, hash)
	if err != nil {
		return history.User{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// If anyone logged out since we asked, our answer may already be wrong,
	// so do not keep it.
	if c.logouts == logouts {
		if len(c.users) >= maxCachedSessions {
			clear(c.users)
		}
		c.users[string(hash)] = cachedUser{u, expires}
	}
	return u, nil
}

// end deletes a session for good.
func (c *sessionCache) end(ctx context.Context, hash []byte) error {
	err := c.db.DeleteSession(ctx, hash)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logouts++
	delete(c.users, string(hash))
	return err
}
