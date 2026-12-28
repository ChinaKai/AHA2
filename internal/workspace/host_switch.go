package workspace

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ErrSwitchConfirmationInvalid  = errors.New("local login switch confirmation is invalid")
	ErrSwitchConfirmationExpired  = errors.New("local login switch confirmation has expired")
	ErrSwitchConfirmationCapacity = errors.New("too many active local login switch confirmations; try again shortly")
	ErrSwitchLocalStateChanged    = errors.New("the local login state changed before confirmation completed")
)

const (
	DefaultSwitchConfirmationTTL = 5 * time.Minute
	defaultMaxConsumedTokens     = 1024
)

// HostRuntimeInfo identifies the actual host, OS and service user of the
// running AHA server process. Never derived from browser or remote workspace input.
type HostRuntimeInfo struct {
	Host string `json:"host"`
	OS   string `json:"host_os"`
	User string `json:"host_user"`
}

func CurrentHostRuntimeInfo() HostRuntimeInfo {
	host, _ := os.Hostname()
	host = strings.TrimSpace(host)
	serviceUser := ""
	if current, err := user.Current(); err == nil && strings.TrimSpace(current.Username) != "" {
		serviceUser = strings.TrimSpace(current.Username)
	}
	if serviceUser == "" {
		for _, key := range []string{"USER", "USERNAME", "LOGNAME"} {
			if value := strings.TrimSpace(os.Getenv(key)); value != "" {
				serviceUser = value
				break
			}
		}
	}
	return HostRuntimeInfo{
		Host: host,
		OS:   runtime.GOOS,
		User: serviceUser,
	}
}

// LocalSwitchConfirmation carries the owner's explicit confirmation for
// overwriting the AHA server user's default CLI login.
type LocalSwitchConfirmation struct {
	Host        string `json:"host"`
	HostOS      string `json:"host_os"`
	HostUser    string `json:"host_user"`
	Email       string `json:"email"`
	Scope       string `json:"scope"`
	LocalState  string `json:"local_state"`
	SwitchToken string `json:"switch_token"`
	Confirmed   bool   `json:"confirmed"`
}

// SwitchTokenSigner mints and verifies short-lived, single-use confirmation
// tokens bound to the server host identity and observed local login snapshot.
type SwitchTokenSigner struct {
	key        []byte
	maxEntries int
	mu         sync.Mutex
	used       map[string]time.Time
}

func NewSwitchTokenSigner() *SwitchTokenSigner {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%d", os.Getpid(), time.Now().UnixNano())))
		copy(key, sum[:])
	}
	return &SwitchTokenSigner{
		key:        key,
		maxEntries: defaultMaxConsumedTokens,
		used:       map[string]time.Time{},
	}
}

func (s *SwitchTokenSigner) limit() int {
	if s.maxEntries > 0 {
		return s.maxEntries
	}
	return defaultMaxConsumedTokens
}

func (s *SwitchTokenSigner) Issue(provider string, info HostRuntimeInfo, state, accountID, fingerprint string, now time.Time, ttl time.Duration) (string, time.Time) {
	if ttl <= 0 {
		ttl = DefaultSwitchConfirmationTTL
	}
	expiresAt := now.UTC().Add(ttl).Truncate(time.Second)
	nonceBytes := make([]byte, 12)
	_, _ = rand.Read(nonceBytes)
	nonce := hex.EncodeToString(nonceBytes)
	payload := strings.Join([]string{
		provider,
		info.Host,
		info.OS,
		info.User,
		state,
		accountID,
		fingerprint,
		strconv.FormatInt(expiresAt.Unix(), 10),
		nonce,
	}, "\n")
	encoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	mac := s.sign(encoded)
	return encoded + "." + mac, expiresAt
}

type VerifiedSwitchToken struct {
	Nonce       string
	ExpiresAt   time.Time
	State       string
	AccountID   string
	Fingerprint string
}

// VerifyHeader validates the token's HMAC signature, provider, host/OS/user
// binding, expiration, and single-use status without checking local state yet.
// Call MatchesState against the authoritative snapshot before consuming.
func (s *SwitchTokenSigner) VerifyHeader(token, provider string, info HostRuntimeInfo, now time.Time) (VerifiedSwitchToken, error) {
	dot := strings.IndexByte(token, '.')
	if dot <= 0 || dot >= len(token)-1 {
		return VerifiedSwitchToken{}, ErrSwitchConfirmationInvalid
	}
	encoded, macHex := token[:dot], token[dot+1:]
	expectedMAC := s.sign(encoded)
	if !hmac.Equal([]byte(macHex), []byte(expectedMAC)) {
		return VerifiedSwitchToken{}, ErrSwitchConfirmationInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return VerifiedSwitchToken{}, ErrSwitchConfirmationInvalid
	}
	parts := strings.Split(string(raw), "\n")
	if len(parts) != 9 {
		return VerifiedSwitchToken{}, ErrSwitchConfirmationInvalid
	}
	tokProvider, tokHost, tokOS, tokUser, tokState, tokAccountID, tokFingerprint, expStr, nonce :=
		parts[0], parts[1], parts[2], parts[3], parts[4], parts[5], parts[6], parts[7], parts[8]
	if tokProvider != provider || tokHost != info.Host || tokOS != info.OS || tokUser != info.User || nonce == "" {
		return VerifiedSwitchToken{}, ErrSwitchConfirmationInvalid
	}
	expUnix, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return VerifiedSwitchToken{}, ErrSwitchConfirmationInvalid
	}
	expiresAt := time.Unix(expUnix, 0).UTC()
	if now.UTC().After(expiresAt) {
		return VerifiedSwitchToken{}, ErrSwitchConfirmationExpired
	}
	s.mu.Lock()
	_, alreadyUsed := s.used[nonce]
	s.mu.Unlock()
	if alreadyUsed {
		return VerifiedSwitchToken{}, ErrSwitchConfirmationExpired
	}
	return VerifiedSwitchToken{
		Nonce:       nonce,
		ExpiresAt:   expiresAt,
		State:       tokState,
		AccountID:   tokAccountID,
		Fingerprint: tokFingerprint,
	}, nil
}

func (v VerifiedSwitchToken) MatchesState(currentState, currentFingerprint string) error {
	if v.State != currentState || v.Fingerprint != currentFingerprint {
		return ErrSwitchLocalStateChanged
	}
	return nil
}

func (s *SwitchTokenSigner) Verify(token, provider string, info HostRuntimeInfo, currentState, currentFingerprint string, now time.Time) (VerifiedSwitchToken, error) {
	v, err := s.VerifyHeader(token, provider, info, now)
	if err != nil {
		return VerifiedSwitchToken{}, err
	}
	if err := v.MatchesState(currentState, currentFingerprint); err != nil {
		return VerifiedSwitchToken{}, err
	}
	return v, nil
}

// Consume marks a verified nonce as used until its expiry. Expired entries are
// pruned first, but unexpired entries are NEVER evicted; if the table remains
// full of unexpired entries, Consume rejects the request with
// ErrSwitchConfirmationCapacity so single-use replay protection cannot be bypassed.
func (s *SwitchTokenSigner) Consume(nonce string, expiresAt, now time.Time) error {
	if nonce == "" {
		return ErrSwitchConfirmationInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	nowUTC := now.UTC()
	for key, exp := range s.used {
		if nowUTC.After(exp) {
			delete(s.used, key)
		}
	}
	if _, exists := s.used[nonce]; exists {
		return ErrSwitchConfirmationExpired
	}
	if len(s.used) >= s.limit() {
		return ErrSwitchConfirmationCapacity
	}
	s.used[nonce] = expiresAt
	return nil
}

func (s *SwitchTokenSigner) sign(encoded string) string {
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write([]byte(encoded))
	return hex.EncodeToString(mac.Sum(nil))
}

// LocalStateFingerprint returns a short, non-reversible fingerprint of the local
// login state without exposing any credential bytes.
func LocalStateFingerprint(parts ...[]byte) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte(strconv.Itoa(len(part))))
		_, _ = h.Write([]byte{':'})
		_, _ = h.Write(part)
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// WriteFileAtomic writes data to path via a 0600 temporary file in the same
// directory and atomically replaces path. Existing symlinks or directories at
// path are rejected.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("target path is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".aha-switch-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if perm == 0 {
		perm = 0o600
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// RemoveFileIfRegular deletes path if it is a regular file and succeeds when
// path is already absent.
func RemoveFileIfRegular(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("target path is not a regular file")
	}
	return os.Remove(path)
}
