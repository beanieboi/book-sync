package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// OIDC is the authorization code flow with PKCE against one issuer. The ID
// token comes straight from the token endpoint over TLS, so its signature is
// not checked (ADR 0010); iss, aud, exp and nonce are.
type OIDC struct {
	Issuer       string
	ClientID     string
	ClientSecret string

	mu     sync.Mutex
	disc   *discovery
	discAt time.Time

	flows sync.Map // state -> flow
}

type discovery struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	Issuer                string `json:"issuer"`
}

type flow struct {
	nonce, verifier, redirect, next string
	created                         time.Time
}

var httpClient = &http.Client{Timeout: 15 * time.Second}

// Enabled reports whether an issuer is configured.
func (o *OIDC) Enabled() bool { return o != nil && o.Issuer != "" }

func (o *OIDC) discover(ctx context.Context) (*discovery, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.disc != nil && time.Since(o.discAt) < time.Hour {
		return o.disc, nil
	}
	u := strings.TrimSuffix(o.Issuer, "/") + "/.well-known/openid-configuration"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("discovery: HTTP %d", resp.StatusCode)
	}
	var d discovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	if d.Issuer != o.Issuer {
		return nil, fmt.Errorf("discovery: issuer %q does not match configured %q", d.Issuer, o.Issuer)
	}
	o.disc, o.discAt = &d, time.Now()
	return o.disc, nil
}

// Start returns the URL to send the browser to. redirect is our callback
// URL, next the path to return to afterwards.
func (o *OIDC) Start(ctx context.Context, redirect, next string) (string, error) {
	d, err := o.discover(ctx)
	if err != nil {
		return "", err
	}
	state := RandomToken()
	f := flow{nonce: RandomToken(), verifier: RandomToken(), redirect: redirect, next: next, created: time.Now()}
	o.flows.Store(state, f)
	o.sweep()
	sum := sha256.Sum256([]byte(f.verifier))
	v := url.Values{
		"response_type":         {"code"},
		"client_id":             {o.ClientID},
		"redirect_uri":          {redirect},
		"scope":                 {"openid profile"},
		"state":                 {state},
		"nonce":                 {f.nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	return d.AuthorizationEndpoint + "?" + v.Encode(), nil
}

func (o *OIDC) sweep() {
	o.flows.Range(func(k, v any) bool {
		if time.Since(v.(flow).created) > 10*time.Minute {
			o.flows.Delete(k)
		}
		return true
	})
}

// Claims is what we read from the ID token.
type Claims struct {
	Subject           string `json:"sub"`
	PreferredUsername string `json:"preferred_username"`
	Name              string `json:"name"`
}

// Finish exchanges the code and returns the verified claims and the "next"
// path given to Start.
func (o *OIDC) Finish(ctx context.Context, state, code string) (*Claims, string, error) {
	v, ok := o.flows.LoadAndDelete(state)
	if !ok {
		return nil, "", errors.New("unknown or expired login state")
	}
	f := v.(flow)
	d, err := o.discover(ctx)
	if err != nil {
		return nil, "", err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {f.redirect},
		"client_id":     {o.ClientID},
		"client_secret": {o.ClientSecret},
		"code_verifier": {f.verifier},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, d.TokenEndpoint, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("token: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("token: HTTP %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.IDToken == "" {
		return nil, "", errors.New("token: no id_token in response")
	}
	claims, err := parseIDToken(tok.IDToken, o.Issuer, o.ClientID, f.nonce)
	if err != nil {
		return nil, "", err
	}
	return claims, f.next, nil
}

func parseIDToken(raw, issuer, clientID, nonce string) (*Claims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, errors.New("id_token: not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("id_token: %w", err)
	}
	var c struct {
		Claims
		Iss   string          `json:"iss"`
		Aud   json.RawMessage `json:"aud"`
		Exp   int64           `json:"exp"`
		Nonce string          `json:"nonce"`
	}
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, fmt.Errorf("id_token: %w", err)
	}
	if c.Iss != issuer {
		return nil, fmt.Errorf("id_token: issuer %q", c.Iss)
	}
	if !audContains(c.Aud, clientID) {
		return nil, errors.New("id_token: audience mismatch")
	}
	if time.Now().Unix() > c.Exp {
		return nil, errors.New("id_token: expired")
	}
	if c.Nonce != nonce {
		return nil, errors.New("id_token: nonce mismatch")
	}
	if c.PreferredUsername == "" {
		return nil, errors.New("id_token: no preferred_username claim")
	}
	return &c.Claims, nil
}

func audContains(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		for _, a := range many {
			if a == want {
				return true
			}
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
