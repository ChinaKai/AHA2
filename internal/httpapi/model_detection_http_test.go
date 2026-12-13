package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestDetectModelsHandlerCancelsProviderRequest(t *testing.T) {
	t.Parallel()
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	started := make(chan struct{})
	cancelled := make(chan struct{})
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		close(started)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-release:
		}
	}))
	defer upstream.Close()
	defer close(release)
	now := time.Now().UTC()
	if err := database.UpsertProvider(t.Context(), domain.Provider{
		ID: "cancel-catalog", Name: "Cancel Catalog", BaseURL: upstream.URL + "/v1", AuthStyle: "none",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/providers/detect-models",
		strings.NewReader(`{"provider_id":"cancel-catalog"}`))
	server := &Server{store: database}
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.detectModelsHandler(httptest.NewRecorder(), request)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the provider never received /v1/models")
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the provider request continued after cancellation")
	}
	<-done
}

func newModelDetectionHTTPTest(t *testing.T, jobs *modelDetectionJobs) (*httptest.Server, *http.Client, string, domain.Provider) {
	t.Helper()
	database, err := currentSchemaStoreTemplate.Open(context.Background(), filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	provider := domain.Provider{
		ID: "provider-job-test", Name: "Provider Job Test", BaseURL: "https://provider.invalid/v1", AuthStyle: "bearer",
		CredentialRef: "provider/provider-job-test/credential", CredentialConfigured: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := database.UpsertProvider(context.Background(), provider); err != nil {
		t.Fatal(err)
	}
	secretStore := &fakeSecretStore{values: map[string]string{provider.CredentialRef: "model-job-secret"}}
	apiServer := New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour), Secrets: secretStore})
	apiServer.modelDetectionJobs = jobs
	server := httptest.NewServer(apiServer.Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	return server, client, csrf, provider
}

func postModelDetectionJob(t *testing.T, client *http.Client, url, csrf string) modelDetectionJobView {
	t.Helper()
	response := requestJSON(t, client, http.MethodPost, url, nil, csrf)
	var payload struct {
		Job modelDetectionJobView `json:"job"`
	}
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusAccepted || payload.Job.ID == "" {
		t.Fatalf("create job status=%d payload=%#v", response.StatusCode, payload)
	}
	return payload.Job
}

func readModelDetectionEvents(t *testing.T, client *http.Client, url string, after string) string {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if after != "" {
		request.Header.Set("Last-Event-ID", after)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("events status=%d content-type=%q body=%s", response.StatusCode, response.Header.Get("Content-Type"), body)
	}
	return string(body)
}

func TestModelDetectionHTTPJobSSEAndCancelLifecycle(t *testing.T) {
	jobs := newModelDetectionJobs()
	models := make([]gateway.DetectedModel, 9)
	for index := range models {
		models[index] = gateway.DetectedModel{ID: string(rune('a' + index))}
	}
	jobs.detect = func(_ context.Context, _ domain.Provider, apiKey string) (gateway.Result, error) {
		if apiKey != "model-job-secret" {
			t.Errorf("provider credential was not supplied to transient detector")
		}
		return gateway.Result{AuthStyle: "bearer", Models: models}, nil
	}
	jobs.probe = func(context.Context, domain.Provider, string, string, string) (map[string]string, string, map[string]string) {
		t.Fatal("catalog job must not probe model capabilities")
		return nil, "", nil
	}
	server, client, csrf, provider := newModelDetectionHTTPTest(t, jobs)
	baseURL := server.URL + "/api/v1/providers/" + provider.ID + "/model-detection-jobs"
	created := postModelDetectionJob(t, client, baseURL, csrf)
	eventsURL := baseURL + "/" + created.ID + "/events"
	stream := readModelDetectionEvents(t, client, eventsURL, "")
	catalog := strings.Index(stream, "event: catalog")
	done := strings.Index(stream, "event: done")
	if catalog < 0 || done <= catalog {
		t.Fatalf("incremental event order is invalid: %s", stream)
	}
	if got := strings.Count(stream, "event: result"); got != 0 {
		t.Fatalf("automatic result events=%d want=0", got)
	}
	if got := strings.Count(stream, "event: progress"); got != 1 {
		t.Fatalf("progress events=%d want=1", got)
	}
	if strings.Contains(stream, "model-job-secret") {
		t.Fatal("credential leaked into model detection events")
	}
	replayed := readModelDetectionEvents(t, client, eventsURL, "2")
	if strings.Contains(replayed, "event: catalog") || !strings.Contains(replayed, "event: done") {
		t.Fatalf("Last-Event-ID replay is invalid: %s", replayed)
	}

	var probedModel string
	jobs.probe = func(_ context.Context, _ domain.Provider, apiKey, authStyle, modelID string) (map[string]string, string, map[string]string) {
		if apiKey != "model-job-secret" || authStyle != "bearer" {
			t.Fatalf("probe credentials=%q auth=%q", apiKey, authStyle)
		}
		probedModel = modelID
		return map[string]string{"responses": "supported", "anthropic_messages": "unsupported"}, "https://provider.invalid/anthropic", nil
	}
	probeResponse := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/providers/"+provider.ID+"/model-probes",
		map[string]any{"model_id": "a", "auth_style": "bearer"}, csrf)
	var probePayload struct {
		Model            gateway.DetectedModel `json:"model"`
		AnthropicBaseURL string                `json:"anthropic_base_url"`
	}
	decodeResponse(t, probeResponse, &probePayload)
	if probeResponse.StatusCode != http.StatusOK || probedModel != "a" ||
		probePayload.Model.Capabilities["responses"] != "supported" ||
		probePayload.AnthropicBaseURL == "" {
		t.Fatalf("probe status=%d payload=%#v", probeResponse.StatusCode, probePayload)
	}

	jobs.detect = func(ctx context.Context, _ domain.Provider, _ string) (gateway.Result, error) {
		<-ctx.Done()
		return gateway.Result{}, ctx.Err()
	}
	cancelJob := postModelDetectionJob(t, client, baseURL, csrf)
	_, err := jobs.get("", provider.ID, cancelJob.ID)
	if !errors.Is(err, errModelDetectionJobNotFound) {
		t.Fatalf("job accepted an empty owner binding: %v", err)
	}
	response := requestJSON(t, client, http.MethodPost, baseURL+"/"+cancelJob.ID+"/cancel", nil, csrf)
	var cancelPayload struct {
		Job modelDetectionJobView `json:"job"`
	}
	decodeResponse(t, response, &cancelPayload)
	if response.StatusCode != http.StatusOK || (cancelPayload.Job.Status != "cancelling" && cancelPayload.Job.Status != "cancelled") {
		t.Fatalf("cancel status=%d payload=%#v", response.StatusCode, cancelPayload)
	}
	cancelStream := readModelDetectionEvents(t, client, baseURL+"/"+cancelJob.ID+"/events", "")
	if strings.Contains(cancelStream, "event: catalog") || !strings.Contains(cancelStream, `"status":"cancelled"`) {
		t.Fatalf("cancelled stream is invalid: %s", cancelStream)
	}
	encoded, _ := json.Marshal(cancelPayload.Job)
	if strings.Contains(string(encoded), "model-job-secret") {
		t.Fatalf("credential leaked into cancel response: %s", encoded)
	}
}

func TestProbeProviderModelRetriesTransientAndAuthFailures(t *testing.T) {
	jobs := newModelDetectionJobs()
	var calls []string
	jobs.probe = func(_ context.Context, _ domain.Provider, _ string, authStyle, _ string) (map[string]string, string, map[string]string) {
		calls = append(calls, authStyle)
		return map[string]string{
			"responses": "unavailable", "chat_completions": "unavailable", "anthropic_messages": "unavailable",
		}, "", nil
	}
	server, client, csrf, provider := newModelDetectionHTTPTest(t, jobs)
	probe := func() (int, gateway.DetectedModel) {
		response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/providers/"+provider.ID+"/model-probes",
			map[string]any{"model_id": "retry-model", "auth_style": "bearer"}, csrf)
		var payload struct {
			Model gateway.DetectedModel `json:"model"`
		}
		decodeResponse(t, response, &payload)
		return response.StatusCode, payload.Model
	}

	if status, model := probe(); status != http.StatusOK || len(calls) != 2 || calls[0] != "bearer" || calls[1] != "bearer" ||
		model.Capabilities["responses"] != "unavailable" {
		t.Fatalf("transient retry status=%d calls=%v model=%#v", status, calls, model)
	}

	calls = nil
	jobs.probe = func(_ context.Context, _ domain.Provider, _ string, authStyle, _ string) (map[string]string, string, map[string]string) {
		calls = append(calls, authStyle)
		if len(calls) == 1 {
			return map[string]string{
				"responses": "unauthorized", "chat_completions": "unauthorized", "anthropic_messages": "unauthorized",
			}, "", nil
		}
		return map[string]string{"responses": "supported"}, "", nil
	}
	if status, model := probe(); status != http.StatusOK || len(calls) != 2 || calls[1] != "auto" ||
		model.Capabilities["responses"] != "supported" {
		t.Fatalf("auth retry status=%d calls=%v model=%#v", status, calls, model)
	}
}

func TestModelDetectionJobErrorAndTTLExpiry(t *testing.T) {
	jobs := newModelDetectionJobs()
	jobs.ttl = 50 * time.Millisecond
	jobs.detect = func(context.Context, domain.Provider, string) (gateway.Result, error) {
		return gateway.Result{}, errors.New("catalog unavailable")
	}
	created := jobs.start("owner", domain.Provider{ID: "provider"}, "transient-secret")
	job, err := jobs.get("owner", "provider", created.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitModelDetectionStatus(t, job, "failed")
	events, terminal, _ := job.eventsAfter(0)
	if !terminal || len(events) != 2 || events[0].Type != "error" || events[1].Type != "done" {
		t.Fatalf("failure events=%#v terminal=%t", events, terminal)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err := jobs.get("owner", "provider", created.ID); errors.Is(err, errModelDetectionJobNotFound) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("terminal model detection job was not removed after TTL")
}
