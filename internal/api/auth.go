// Package api exposes the executor over HTTP and the optional RESP2 listener.
// Both listeners authenticate with the same credential table and call the
// same Service, so a question gets the same answer and the same permission
// decision whichever way it arrives.
package api

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/snclabs/splice-cache/internal/core"
)

type credential struct {
	hash      [32]byte
	principal *core.Principal
	revoked   atomic.Bool
}

// Authn is the credential table. Tokens are stored as SHA-256 digests; the
// file never holds a usable secret.
type Authn struct {
	mu        sync.RWMutex
	byHash    map[[32]byte]*credential
	path      string
	modified  time.Time
	anonymous *core.Principal // demo mode only
}

// NewAuthn loads a credentials file ("" for none).
func NewAuthn(path string) (*Authn, error) {
	a := &Authn{byHash: map[[32]byte]*credential{}, path: path}
	if path == "" {
		return a, nil
	}
	return a, a.Reload()
}

// AllowAnonymous lets unauthenticated callers read as p. Demo mode only.
func (a *Authn) AllowAnonymous(p *core.Principal) { a.anonymous = p }

// Anonymous returns the principal of unauthenticated callers, or nil.
func (a *Authn) Anonymous() *core.Principal { return a.anonymous }

// HashToken returns the digest stored for a token.
func HashToken(token string) [32]byte { return sha256.Sum256([]byte(token)) }

// NewToken returns a fresh random token.
func NewToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "sct_" + hex.EncodeToString(b[:])
}

// CredentialLine renders one line of a credentials file.
func CredentialLine(id, role, tenant, group string, namespaces []string, token string) string {
	h := HashToken(token)
	return fmt.Sprintf("%s %s %s %s %s sha256:%s", id, role, tenant, group, strings.Join(namespaces, ","), hex.EncodeToString(h[:]))
}

// Add registers a credential held only in memory (the demo's local admin).
func (a *Authn) Add(p *core.Principal, token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.addLocked(p, HashToken(token))
}

func (a *Authn) addLocked(p *core.Principal, h [32]byte) {
	c := &credential{hash: h, principal: p}
	p.Valid = func() bool { return !c.revoked.Load() }
	if old := a.byHash[h]; old != nil {
		old.revoked.Store(true)
	}
	a.byHash[h] = c
}

// Reload re-reads the credentials file. On any error the table in use stays.
//
// Each line reads: id role tenant group namespaces sha256:<hex digest>
func (a *Authn) Reload() error {
	if a.path == "" {
		return nil
	}
	st, err := os.Stat(a.path)
	if err != nil {
		return err
	}
	f, err := os.Open(a.path)
	if err != nil {
		return err
	}
	defer f.Close()
	type parsed struct {
		p *core.Principal
		h [32]byte
	}
	var list []parsed
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 6 || !strings.HasPrefix(f[5], "sha256:") {
			return fmt.Errorf("%s line %d: want \"id role tenant group namespaces sha256:<digest>\"", a.path, n)
		}
		role, ok := core.ParseRole(f[1])
		if !ok {
			return fmt.Errorf("%s line %d: unknown role %q (reader, operator, admin)", a.path, n, f[1])
		}
		raw, err := hex.DecodeString(strings.TrimPrefix(f[5], "sha256:"))
		if err != nil || len(raw) != 32 {
			return fmt.Errorf("%s line %d: the digest must be 64 hex characters", a.path, n)
		}
		var h [32]byte
		copy(h[:], raw)
		list = append(list, parsed{&core.Principal{ID: f[0], Role: role, Tenant: f[2], Group: f[3], Namespaces: strings.Split(f[4], ",")}, h})
	}
	if err := sc.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	next := map[[32]byte]*credential{}
	for h, c := range a.byHash {
		if c.principal.ID == "local-admin" {
			next[h] = c // the in-memory demo credential is not file-backed
		}
	}
	old := a.byHash
	a.byHash = next
	for _, c := range list {
		// Keep the same principal for an unchanged credential, so requests in
		// flight stay valid; a changed or removed line invalidates them.
		if prev := old[c.h]; prev != nil && samePrincipal(prev.principal, c.p) {
			a.byHash[c.h] = prev
			continue
		}
		a.addLocked(c.p, c.h)
	}
	// Whatever is no longer in the table stops being valid for requests in flight.
	for h, c := range old {
		if a.byHash[h] != c {
			c.revoked.Store(true)
		}
	}
	a.modified = st.ModTime()
	return nil
}

func samePrincipal(a, b *core.Principal) bool {
	return a.ID == b.ID && a.Role == b.Role && a.Tenant == b.Tenant && a.Group == b.Group &&
		strings.Join(a.Namespaces, ",") == strings.Join(b.Namespaces, ",")
}

// Watch reloads the file when it changes, until stop is closed.
func (a *Authn) Watch(stop <-chan struct{}, onError func(error)) {
	if a.path == "" {
		return
	}
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			st, err := os.Stat(a.path)
			if err != nil {
				continue
			}
			a.mu.RLock()
			changed := !st.ModTime().Equal(a.modified)
			a.mu.RUnlock()
			if changed {
				if err := a.Reload(); err != nil && onError != nil {
					onError(err)
				}
			}
		}
	}
}

// Authenticate resolves a bearer token. An empty token yields the anonymous
// principal when one is allowed.
func (a *Authn) Authenticate(token string) (*core.Principal, bool) {
	if token == "" {
		return a.anonymous, a.anonymous != nil
	}
	h := HashToken(token)
	a.mu.RLock()
	c := a.byHash[h]
	a.mu.RUnlock()
	if c == nil || subtle.ConstantTimeCompare(c.hash[:], h[:]) != 1 {
		return nil, false
	}
	return c.principal, true
}

// Count returns the number of credentials loaded.
func (a *Authn) Count() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.byHash)
}
