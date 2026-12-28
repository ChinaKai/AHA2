package codexaccount

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/proxyconfig"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

type AccountStore interface {
	UpsertCodexAccount(context.Context, domain.CodexAccount) error
	CodexAccount(context.Context, string) (domain.CodexAccount, error)
	ListCodexAccounts(context.Context) ([]domain.CodexAccount, error)
	DeleteCodexAccount(context.Context, string) error
	ProxySettings(context.Context) (domain.ProxySettings, error)
}

type SecretStore interface {
	PutMany(map[string]string) error
	DeleteMany([]string) error
	Get(string) (string, bool)
}

type ProxyRuntime interface {
	Client(context.Context, *http.Client) (*http.Client, error)
}

type Login struct {
	ID           string               `json:"id"`
	Status       string               `json:"status"`
	AuthURL      string               `json:"auth_url"`
	Account      *domain.CodexAccount `json:"account,omitempty"`
	Error        string               `json:"error,omitempty"`
	StartedAt    time.Time            `json:"started_at"`
	UpdatedAt    time.Time            `json:"updated_at"`
	ProxyEnabled bool                 `json:"proxy_enabled"`
	state        string
	codeVerifier string
	expiresAt    time.Time
}

type Manager struct {
	workspace.HostLoginGate
	ctx          context.Context
	store        AccountStore
	secrets      SecretStore
	httpClient   *http.Client
	authURL      string
	tokenURL     string
	usageURL     string
	modelsURL    string
	proxyRuntime ProxyRuntime

	// codexBinary is probed with --version whenever a request needs
	// client_version; see currentClientVersion.
	codexBinary   string
	detectVersion codexVersionDetector
	clock         func() time.Time
	// versionMu guards the three fields below; it is never held while
	// codex runs.
	versionMu        sync.Mutex
	clientVersion    string // last successfully detected version, "" if none
	versionCheckedAt time.Time
	versionProbe     chan struct{} // closed when the running probe ends; nil if none

	importValidationConcurrency  int
	importValidationTimeout      time.Duration
	importValidationTotalTimeout time.Duration

	mu       sync.Mutex
	importMu sync.Mutex
	logins   map[string]*Login
	accounts map[string]*sync.Mutex
}

func (m *Manager) SetProxyRuntime(runtime ProxyRuntime) {
	m.proxyRuntime = runtime
}

// SetHTTPEndpoints overrides the OAuth token, usage, and model catalog
// endpoints. Empty strings keep the current value. Production uses the defaults
// from New; tests and compatible gateways can point these at a local server.
func (m *Manager) SetHTTPEndpoints(tokenURL, usageURL, modelsURL string) {
	if tokenURL != "" {
		m.tokenURL = tokenURL
	}
	if usageURL != "" {
		m.usageURL = usageURL
	}
	if modelsURL != "" {
		m.modelsURL = modelsURL
	}
}

const (
	oauthClientID    = "app_EMoamEEZ73f0CkXaXp7hrann"
	oauthRedirectURI = "http://localhost:1455/auth/callback"
	oauthLoginTTL    = 10 * time.Minute
)

func New(ctx context.Context, store AccountStore, secrets SecretStore, _ string, codexBinary string) *Manager {
	return &Manager{
		ctx: ctx, store: store, secrets: secrets,
		httpClient:                   &http.Client{Timeout: 30 * time.Second},
		authURL:                      "https://auth.openai.com/oauth/authorize",
		tokenURL:                     "https://auth.openai.com/oauth/token",
		usageURL:                     "https://chatgpt.com/backend-api/wham/usage",
		modelsURL:                    "https://chatgpt.com/backend-api/codex/models",
		codexBinary:                  codexBinary,
		detectVersion:                detectCodexClientVersion,
		importValidationConcurrency:  defaultImportValidationConcurrency,
		importValidationTimeout:      defaultImportValidationTimeout,
		importValidationTotalTimeout: defaultImportValidationTotalTimeout,
		logins:                       map[string]*Login{}, accounts: map[string]*sync.Mutex{},
	}
}

func (m *Manager) List(ctx context.Context) ([]domain.CodexAccount, error) {
	items, err := m.store.ListCodexAccounts(ctx)
	for i := range items {
		items[i].UsageError = storedRefreshReason(items[i].UsageError)
		items[i].ModelsError = storedRefreshReason(items[i].ModelsError)
	}
	return items, err
}

func (m *Manager) ImportLocal(ctx context.Context) (domain.CodexAccount, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return domain.CodexAccount{}, err
	}
	release, err := m.UseHostLogin(ctx)
	if err != nil {
		return domain.CodexAccount{}, err
	}
	defer release()
	dir, err := (workspace.HostProfiles{Home: home, Provider: "codex"}).ImportDir(os.Getenv("CODEX_HOME"))
	if err != nil {
		return domain.CodexAccount{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		return domain.CodexAccount{}, fmt.Errorf("读取本机 Codex 登录失败: %w", err)
	}
	return m.Import(ctx, data, "")
}

func (m *Manager) Import(ctx context.Context, data []byte, label string) (domain.CodexAccount, error) {
	return m.importWithProxy(ctx, data, label, nil, true)
}

func (m *Manager) importWithProxy(ctx context.Context, data []byte, label string, proxyEnabled *bool, validate bool) (domain.CodexAccount, error) {
	metadata, err := parseAuth(data)
	if err != nil {
		return domain.CodexAccount{}, err
	}
	if !validate {
		account, _, err := m.saveImportedAccount(ctx, metadata, nil, data, label, proxyEnabled, nil)
		return account, err
	}
	credentials, err := parseAccountCredentials(mustJSON(metadata.Raw))
	if err != nil {
		return domain.CodexAccount{}, fmt.Errorf("导入的 Codex 凭据无法验证: %w", err)
	}
	items, err := m.store.ListCodexAccounts(ctx)
	if err != nil {
		return domain.CodexAccount{}, err
	}
	if existing := matchExistingAccount(items, metadata); existing != nil {
		decision := m.evaluateExistingImport(ctx, *existing, metadata, credentials)
		switch decision.kind {
		case importDecisionAlreadyPresent:
			return *existing, nil
		case importDecisionValid:
			account, _, err := m.saveImportedAccount(
				context.WithoutCancel(ctx), metadata, decision.rawOverride, data, label, proxyEnabled,
				pinnedExistingID(existing.ID),
			)
			return account, err
		case importDecisionUnverified:
			return domain.CodexAccount{}, errors.New("暂时无法验证导入的 Codex 凭据，请检查网络后重试")
		default:
			return domain.CodexAccount{}, fmt.Errorf("导入的 Codex 凭据验证失败: %s", decision.reason)
		}
	}
	decision := m.evaluateNewImport(ctx, credentials)
	switch decision.kind {
	case importDecisionValid:
		account, _, err := m.saveImportedAccount(
			context.WithoutCancel(ctx), metadata, decision.rawOverride, data, label, proxyEnabled,
			pinnedExistingID(""),
		)
		return account, err
	case importDecisionUnverified:
		return domain.CodexAccount{}, errors.New("暂时无法验证导入的 Codex 凭据，请检查网络后重试")
	default:
		return domain.CodexAccount{}, fmt.Errorf("导入的 Codex 凭据验证失败: %s", decision.reason)
	}
}

func (m *Manager) saveImportedAccount(
	ctx context.Context,
	metadata parsedAuth,
	rawOverride map[string]any,
	legacyData []byte,
	label string,
	proxyEnabled *bool,
	expectedExistingID *string,
) (domain.CodexAccount, bool, error) {
	m.importMu.Lock()
	defer m.importMu.Unlock()
	items, err := m.store.ListCodexAccounts(ctx)
	if err != nil {
		return domain.CodexAccount{}, false, err
	}
	id := ""
	var existing *domain.CodexAccount
	for i := range items {
		item := &items[i]
		if metadata.AccountID != "" && item.AccountID == metadata.AccountID {
			existing = item
			break
		}
		if existing == nil && item.AccountID == "" && metadata.Email != "" && strings.EqualFold(item.Email, metadata.Email) {
			existing = item
		}
	}
	if existing != nil {
		id = existing.ID
	} else {
		seed := "codex-export\x00" + metadata.AccountID
		if legacyData != nil {
			seed = metadata.Email + "\x00" + metadata.AccountID + "\x00" + string(legacyData)
		}
		sum := sha256.Sum256([]byte(seed))
		id = fmt.Sprintf("codex_account_%x", sum[:10])
	}
	unlock := m.LockAccount(id)
	defer unlock()
	now := time.Now().UTC()
	email, accountID, planType := metadata.Email, metadata.AccountID, metadata.PlanType
	storedRaw := metadata.Raw
	if rawOverride != nil {
		// A successful refresh rotates tokens and may return a fresh id_token with
		// authoritative identity claims; persist and display those.
		if refreshed, parseErr := parseAuthObject(rawOverride); parseErr == nil {
			if refreshed.Email != "" {
				email = refreshed.Email
			}
			if refreshed.AccountID != "" {
				accountID = refreshed.AccountID
			}
			if refreshed.PlanType != "" {
				planType = refreshed.PlanType
			}
		}
		storedRaw = rawOverride
	}
	account := domain.CodexAccount{
		ID: id, Label: strings.TrimSpace(label), Email: email, AccountID: accountID,
		PlanType: planType, Status: "ready", CredentialRef: credentialRef(id),
		CredentialConfigured: true, UpdatedAt: now, LastUsedAt: now,
	}
	if existing != nil {
		account.ProxyEnabled = existing.ProxyEnabled
	}
	if proxyEnabled != nil {
		account.ProxyEnabled = *proxyEnabled
	}
	if account.Label == "" {
		account.Label = account.Email
	}
	if account.Label == "" {
		account.Label = "Codex " + id[len(id)-8:]
	}
	if existing == nil {
		for i := range items {
			if items[i].ID == id {
				existing = &items[i]
				break
			}
		}
	}
	// Validation pinned the account match it probed. If the store changed while
	// the probe ran (an OAuth login or another import created the same account),
	// applying the probe's conclusion would overwrite credentials that were never
	// validated, so refuse instead.
	if expectedExistingID != nil {
		matchedID := ""
		if existing != nil {
			matchedID = existing.ID
		}
		if matchedID != *expectedExistingID {
			return domain.CodexAccount{}, false, errImportAccountChanged
		}
	}
	if existing != nil {
		account.CreatedAt = existing.CreatedAt
	}
	if account.CreatedAt.IsZero() {
		account.CreatedAt = now
	}
	normalized, _ := json.Marshal(storedRaw)
	previous, hadCredential := m.secrets.Get(account.CredentialRef)
	if err := m.secrets.PutMany(map[string]string{account.CredentialRef: string(normalized)}); err != nil {
		return domain.CodexAccount{}, false, fmt.Errorf("保存 Codex 凭据失败: %w", err)
	}
	if err := m.store.UpsertCodexAccount(ctx, account); err != nil {
		if hadCredential {
			_ = m.secrets.PutMany(map[string]string{account.CredentialRef: previous})
		} else {
			_ = m.secrets.DeleteMany([]string{account.CredentialRef})
		}
		return domain.CodexAccount{}, false, err
	}
	// New credentials may lift an auth or quota failure: the shared model
	// cooldown of this account starts over.
	m.clearModelCooldowns(ctx, account.ID)
	return account, existing != nil, nil
}

func (m *Manager) Delete(ctx context.Context, id string) error {
	m.importMu.Lock()
	defer m.importMu.Unlock()
	unlock := m.LockAccount(id)
	defer unlock()
	account, err := m.store.CodexAccount(ctx, id)
	if err != nil {
		return err
	}
	if err := m.store.DeleteCodexAccount(ctx, id); err != nil {
		return err
	}
	return m.secrets.DeleteMany([]string{account.CredentialRef})
}

func (m *Manager) StartOAuthLogin(useProxy ...bool) (Login, error) {
	state, err := randomURLToken(32)
	if err != nil {
		return Login{}, fmt.Errorf("生成 OAuth state 失败: %w", err)
	}
	verifier, err := randomURLToken(32)
	if err != nil {
		return Login{}, fmt.Errorf("生成 PKCE verifier 失败: %w", err)
	}
	challengeBytes := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"response_type":              {"code"},
		"client_id":                  {oauthClientID},
		"redirect_uri":               {oauthRedirectURI},
		"scope":                      {"openid profile email offline_access api.connectors.read api.connectors.invoke"},
		"code_challenge":             {base64.RawURLEncoding.EncodeToString(challengeBytes[:])},
		"code_challenge_method":      {"S256"},
		"id_token_add_organizations": {"true"},
		"codex_cli_simplified_flow":  {"true"},
		"state":                      {state},
		"originator":                 {"codex_cli_rs"},
	}
	now := time.Now().UTC()
	login := &Login{
		ID: domain.NewID("codex_login"), Status: "awaiting_callback",
		AuthURL: m.authURL + "?" + query.Encode(), StartedAt: now, UpdatedAt: now,
		state: state, codeVerifier: verifier, expiresAt: now.Add(oauthLoginTTL),
	}
	if len(useProxy) > 0 {
		login.ProxyEnabled = useProxy[0]
	}
	m.mu.Lock()
	m.logins[login.ID] = login
	m.mu.Unlock()
	return cloneLogin(login), nil
}

func (m *Manager) SubmitCallback(ctx context.Context, id, callbackURL, label string) (Login, error) {
	parsed, err := url.Parse(strings.TrimSpace(callbackURL))
	if err != nil || parsed.Scheme != "http" || parsed.Host != "localhost:1455" || parsed.Path != "/auth/callback" {
		return Login{}, fmt.Errorf("Callback URL 必须是完整的 %s?... 地址", oauthRedirectURI)
	}

	m.mu.Lock()
	login := m.logins[id]
	if login == nil {
		m.mu.Unlock()
		return Login{}, fmt.Errorf("登录任务不存在")
	}
	if login.Status != "awaiting_callback" {
		m.mu.Unlock()
		return Login{}, fmt.Errorf("登录任务当前状态不允许提交 Callback: %s", login.Status)
	}
	if time.Now().After(login.expiresAt) {
		login.Status = "expired"
		login.UpdatedAt = time.Now().UTC()
		m.mu.Unlock()
		return Login{}, fmt.Errorf("登录链接已过期，请重新生成")
	}
	query := parsed.Query()
	if oauthError := strings.TrimSpace(query.Get("error")); oauthError != "" {
		login.Status = "failed"
		login.Error = oauthError
		login.UpdatedAt = time.Now().UTC()
		m.mu.Unlock()
		return Login{}, fmt.Errorf("OpenAI 登录失败: %s", oauthError)
	}
	if query.Get("state") != login.state {
		m.mu.Unlock()
		return Login{}, fmt.Errorf("Callback state 校验失败")
	}
	code := strings.TrimSpace(query.Get("code"))
	if code == "" {
		m.mu.Unlock()
		return Login{}, fmt.Errorf("Callback URL 缺少授权 code")
	}
	verifier := login.codeVerifier
	proxyEnabled := login.ProxyEnabled
	login.Status = "exchanging"
	login.UpdatedAt = time.Now().UTC()
	m.mu.Unlock()

	authJSON, err := m.exchangeCode(ctx, code, verifier, proxyEnabled)
	if err != nil {
		m.updateLogin(id, func(item *Login) {
			item.Status = "failed"
			item.Error = err.Error()
		})
		return Login{}, err
	}
	account, err := m.importWithProxy(ctx, authJSON, label, &proxyEnabled, false)
	if err != nil {
		m.updateLogin(id, func(item *Login) {
			item.Status = "failed"
			item.Error = err.Error()
		})
		return Login{}, err
	}
	m.updateLogin(id, func(item *Login) {
		item.Status = "succeeded"
		item.Account = &account
		item.state = ""
		item.codeVerifier = ""
	})
	return m.Login(id)
}

func (m *Manager) Login(id string) (Login, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := m.logins[id]
	if item == nil {
		return Login{}, fmt.Errorf("登录任务不存在")
	}
	return cloneLogin(item), nil
}

func (m *Manager) CancelLogin(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := m.logins[id]
	if item == nil {
		return fmt.Errorf("登录任务不存在")
	}
	if item.Status == "awaiting_callback" {
		item.Status = "cancelled"
		item.state = ""
		item.codeVerifier = ""
		item.UpdatedAt = time.Now().UTC()
	}
	return nil
}

func (m *Manager) exchangeCode(ctx context.Context, code, verifier string, useProxy bool) ([]byte, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {oauthRedirectURI},
		"client_id":     {oauthClientID},
		"code_verifier": {verifier},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, m.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("创建 OAuth Token 请求失败: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("User-Agent", "codex_cli_rs")
	client := m.httpClient
	if useProxy && m.proxyRuntime != nil {
		client, err = m.proxyRuntime.Client(ctx, m.httpClient)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy settings: %w", err)
		}
	}
	if useProxy && m.proxyRuntime == nil {
		settings, settingsErr := m.store.ProxySettings(ctx)
		if settingsErr != nil {
			return nil, fmt.Errorf("读取代理设置失败: %w", settingsErr)
		}
		client, settingsErr = proxyconfig.Client(m.httpClient, settings)
		if settingsErr != nil {
			return nil, fmt.Errorf("代理设置无效: %w", settingsErr)
		}
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("请求 OAuth Token 失败: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		message := oauthErrorMessage(io.LimitReader(response.Body, 1<<20))
		if message != "" {
			return nil, fmt.Errorf("OAuth Token 请求失败: HTTP %d: %s", response.StatusCode, message)
		}
		return nil, fmt.Errorf("OAuth Token 请求失败: HTTP %d", response.StatusCode)
	}
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&token); err != nil {
		return nil, fmt.Errorf("解析 OAuth Token 响应失败")
	}
	if strings.TrimSpace(token.AccessToken) == "" || strings.TrimSpace(token.RefreshToken) == "" {
		return nil, fmt.Errorf("OAuth Token 响应缺少 Access Token 或 Refresh Token")
	}
	claims := jwtClaims(token.IDToken)
	if len(claims) == 0 {
		claims = jwtClaims(token.AccessToken)
	}
	authClaims, _ := claims["https://api.openai.com/auth"].(map[string]any)
	accountID := stringClaim(authClaims, "chatgpt_account_id", "account_id")
	auth := map[string]any{
		"auth_mode":      "chatgpt",
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token": token.IDToken, "access_token": token.AccessToken,
			"refresh_token": token.RefreshToken, "account_id": accountID,
		},
		"last_refresh": time.Now().UTC().Format(time.RFC3339),
	}
	return json.Marshal(auth)
}

// refreshErrorMessage keeps the OAuth error code in the message even when the
// response also carries an error_description. Import classification keys off the
// code (for example invalid_refresh_token), while the description is what users
// read.
func refreshErrorMessage(body []byte) string {
	message := oauthErrorMessage(bytes.NewReader(body))
	code := oauthErrorCode(body)
	if code == "" || strings.Contains(strings.ToLower(message), strings.ToLower(code)) {
		return message
	}
	if message == "" {
		return code
	}
	return code + ": " + message
}

func oauthErrorCode(body []byte) string {
	var payload struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	switch value := payload.Error.(type) {
	case string:
		return strings.TrimSpace(value)
	case map[string]any:
		return stringClaim(value, "code", "type")
	default:
		return ""
	}
}

func oauthErrorMessage(reader io.Reader) string {
	var payload struct {
		Error            any    `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.NewDecoder(reader).Decode(&payload); err != nil {
		return ""
	}
	message := strings.TrimSpace(payload.ErrorDescription)
	switch value := payload.Error.(type) {
	case string:
		if message == "" {
			message = value
		}
	case map[string]any:
		parts := make([]string, 0, 3)
		for _, key := range []string{"code", "type", "message"} {
			if item, ok := value[key].(string); ok && strings.TrimSpace(item) != "" {
				parts = append(parts, strings.TrimSpace(item))
			}
		}
		if len(parts) > 0 {
			message = strings.Join(parts, ": ")
		}
	}
	message = strings.Map(func(value rune) rune {
		if value < 0x20 || value == 0x7f {
			return ' '
		}
		return value
	}, message)
	message = strings.Join(strings.Fields(message), " ")
	if len(message) > 300 {
		message = message[:300]
	}
	return message
}

func randomURLToken(size int) (string, error) {
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func (m *Manager) accountMutex(id string) *sync.Mutex {
	m.mu.Lock()
	lock := m.accounts[id]
	if lock == nil {
		lock = &sync.Mutex{}
		m.accounts[id] = lock
	}
	m.mu.Unlock()
	return lock
}

func (m *Manager) LockAccount(id string) func() {
	lock := m.accountMutex(id)
	lock.Lock()
	return lock.Unlock
}

func (m *Manager) PrepareProfile(
	ctx context.Context,
	accountID string,
	item domain.Workspace,
	workDir string,
	sessionID string,
) (string, error) {
	account, err := m.store.CodexAccount(ctx, accountID)
	if err != nil {
		return "", fmt.Errorf("Codex 账号不存在: %w", err)
	}
	authJSON, ok := m.secrets.Get(account.CredentialRef)
	if !ok || strings.TrimSpace(authJSON) == "" {
		return "", fmt.Errorf("Codex 账号凭据未配置")
	}
	profileDir := runtimeProfileDir(item, workDir, sessionID)
	config := "cli_auth_credentials_store = \"file\"\n"
	if item.Transport == "native" {
		if err := os.MkdirAll(profileDir, 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(profileDir, "auth.json"), []byte(authJSON), 0o600); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(profileDir, "config.toml"), []byte(config), 0o600); err != nil {
			return "", err
		}
		return profileDir, nil
	}
	runner := workspace.RunnerFor(item)
	for name, content := range map[string]string{"auth.json": authJSON, "config.toml": config} {
		target := workspace.JoinRemotePath(item, profileDir, name)
		if err := workspace.WriteRemoteTextFile(ctx, runner, target, content); err != nil {
			return "", fmt.Errorf("写入 Codex 账号失败: %w", err)
		}
	}
	return profileDir, nil
}

func (m *Manager) SyncProfile(ctx context.Context, accountID string, item domain.Workspace, profileDir string) {
	var data []byte
	if item.Transport == "native" {
		data, _ = os.ReadFile(filepath.Join(profileDir, "auth.json"))
	} else {
		content, err := workspace.ReadRemoteTextFile(ctx, workspace.RunnerFor(item), workspace.JoinRemotePath(item, profileDir, "auth.json"))
		if err == nil {
			data = []byte(content)
		}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return
	}
	account, err := m.store.CodexAccount(ctx, accountID)
	if err != nil {
		return
	}
	metadata, err := parseAuth(data)
	if err != nil || account.AccountID != "" && metadata.AccountID != "" && account.AccountID != metadata.AccountID {
		return
	}
	normalized, _ := json.Marshal(metadata.Raw)
	_ = m.secrets.PutMany(map[string]string{account.CredentialRef: string(normalized)})
	account.LastUsedAt = time.Now().UTC()
	account.UpdatedAt = account.LastUsedAt
	_ = m.store.UpsertCodexAccount(ctx, account)
}

type parsedAuth struct {
	Raw       map[string]any
	Email     string
	AccountID string
	PlanType  string
}

func parseAuth(data []byte) (parsedAuth, error) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return parsedAuth{}, fmt.Errorf("解析 Codex auth.json 失败: %w", err)
	}
	return parseAuthObject(raw)
}

func parseAuthObject(raw map[string]any) (parsedAuth, error) {
	tokens, _ := raw["tokens"].(map[string]any)
	accessToken, _ := tokens["access_token"].(string)
	idToken, _ := tokens["id_token"].(string)
	personalToken, _ := raw["personal_access_token"].(string)
	if strings.TrimSpace(accessToken) == "" && strings.TrimSpace(personalToken) == "" {
		return parsedAuth{}, fmt.Errorf("auth.json 中没有官方 Codex Access Token")
	}
	claims := jwtClaims(idToken)
	if len(claims) == 0 {
		claims = jwtClaims(accessToken)
	}
	authClaims, _ := claims["https://api.openai.com/auth"].(map[string]any)
	email := stringClaim(claims, "email")
	accountID := stringClaim(authClaims, "chatgpt_account_id", "account_id")
	if accountID == "" {
		accountID, _ = tokens["account_id"].(string)
	}
	return parsedAuth{
		Raw: raw, Email: email, AccountID: accountID,
		PlanType: stringClaim(authClaims, "chatgpt_plan_type"),
	}, nil
}

func jwtClaims(token string) map[string]any {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) < 2 {
		return nil
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var result map[string]any
	_ = json.Unmarshal(data, &result)
	return result
}

func stringClaim(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func credentialRef(id string) string {
	return "codex-account/" + id + "/auth"
}

func runtimeProfileDir(item domain.Workspace, workDir, sessionID string) string {
	if item.Transport == "native" {
		return filepath.Join(workDir, ".aha2-context", "runtime", "codex-auth", sessionID)
	}
	return workspace.JoinRemotePath(item, workDir, ".aha2-context", "runtime", "codex-auth", sessionID)
}

func (m *Manager) updateLogin(id string, update func(*Login)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if item := m.logins[id]; item != nil {
		update(item)
		item.UpdatedAt = time.Now().UTC()
	}
}

func cloneLogin(item *Login) Login {
	copy := *item
	copy.state = ""
	copy.codeVerifier = ""
	copy.expiresAt = time.Time{}
	if item.Account != nil {
		account := *item.Account
		copy.Account = &account
	}
	return copy
}
