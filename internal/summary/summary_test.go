package summary

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	anthropicoption "github.com/anthropics/anthropic-sdk-go/v2/option"
	openaioption "github.com/openai/openai-go/v4/option"
)

// isolate keeps the SDKs from using settings of whoever runs the tests.
func isolate(t *testing.T) {
	for _, name := range []string{
		"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_ORG_ID", "OPENAI_PROJECT_ID",
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_PROFILE",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

type reply struct {
	status int
	body   string
}

// provider answers every request the same way and records the last one.
func provider(t *testing.T, r reply) (url string, path *string, header *http.Header, body *map[string]any) {
	path, header, body = new(string), new(http.Header), new(map[string]any)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		*path, *header = req.URL.Path, req.Header
		raw, _ := io.ReadAll(req.Body)
		if err := json.Unmarshal(raw, body); err != nil {
			t.Errorf("request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(r.status)
		io.WriteString(w, r.body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, path, header, body
}

var articles = []Article{{"CBC", "Bridge closed", "The bridge closed on Monday."}, {"NPR", "A bridge shuts", "Officials shut the bridge."}}

func TestOpenAI(t *testing.T) {
	isolate(t)
	complete := func(r reply) (string, error, string, http.Header, map[string]any) {
		url, path, header, body := provider(t, r)
		m := newOpenAI("key-o", "some-model", openaioption.WithBaseURL(url), openaioption.WithUnsafeAllowHTTP(), openaioption.WithMaxRetries(0))
		out, err := Summarize(t.Context(), m, articles)
		return out, err, *path, *header, *body
	}
	const done = `{"id":"r","object":"response","status":"completed","output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":" It closed. ","annotations":[]}]}]}`
	out, err, path, header, body := complete(reply{200, done})
	if err != nil || out != "It closed." {
		t.Fatalf("got %q, %v", out, err)
	}
	input, _ := body["input"].(string)
	if path != "/responses" || header.Get("Authorization") != "Bearer key-o" || body["model"] != "some-model" || body["store"] != false ||
		!strings.Contains(input, "Outlet: NPR") || !strings.Contains(input, "closed on Monday") {
		t.Errorf("request: %s auth %q %v", path, header.Get("Authorization"), body)
	}
	for want, r := range map[string]reply{
		"API key":        {401, `{"error":{"message":"bad key"}}`},
		"no credit":      {429, `{"error":{"message":"quota"}}`},
		"has a problem":  {500, `{}`},
		"status 404":     {404, `{"error":{"message":"no such model"}}`},
		"did not finish": {200, `{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`},
		"empty answer":   {200, `{"id":"r","status":"completed","output":[]}`},
	} {
		_, err, _, _, _ := complete(r)
		if e, ok := errors.AsType[*Error](err); !ok || !strings.Contains(e.Message, want) {
			t.Errorf("%d: got %v, want %q", r.status, err, want)
		}
	}
}

func TestAnthropic(t *testing.T) {
	isolate(t)
	complete := func(model string, r reply) (string, error, string, http.Header, map[string]any) {
		url, path, header, body := provider(t, r)
		m := newAnthropic("key-a", model, anthropicoption.WithBaseURL(url), anthropicoption.WithMaxRetries(0))
		out, err := Summarize(t.Context(), m, articles)
		return out, err, *path, *header, *body
	}
	answer := func(stop string) reply {
		return reply{200, `{"id":"m","type":"message","role":"assistant","model":"x","stop_reason":"` + stop +
			`","content":[{"type":"thinking","thinking":"","signature":"s"},{"type":"text","text":"It closed."}],"usage":{"input_tokens":1,"output_tokens":1}}`}
	}
	out, err, path, header, body := complete("claude-opus-5-6", answer("end_turn"))
	if err != nil || out != "It closed." {
		t.Fatalf("got %q, %v", out, err)
	}
	if path != "/v1/messages" || header.Get("Authorization") != "Bearer key-a" || body["model"] != "claude-opus-5-6" || body["fallbacks"] != "default" {
		t.Errorf("request: %s auth %q %v", path, header.Get("Authorization"), body)
	}
	if _, _, _, _, body := complete("claude-haiku-5-5", answer("end_turn")); body["fallbacks"] != nil {
		t.Errorf("haiku has fallbacks: %v", body["fallbacks"])
	}
	for want, r := range map[string]reply{
		"API key":        {401, `{"type":"error","error":{"type":"authentication_error","message":"bad"}}`},
		"no credit":      {429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`},
		"declined":       answer("refusal"),
		"did not finish": answer("max_tokens"),
	} {
		_, err, _, _, _ := complete("claude-opus-5-6", r)
		if e, ok := errors.AsType[*Error](err); !ok || !strings.Contains(e.Message, want) {
			t.Errorf("%d: got %v, want %q", r.status, err, want)
		}
	}
}

func TestNew(t *testing.T) {
	isolate(t)
	both := Config{OpenAIKey: "o", AnthropicKey: "a"}
	with := func(c Config, provider string) Config { c.Provider = provider; return c }
	for _, c := range []struct {
		config Config
		want   string // "" for none, "error" for an error
	}{
		{Config{}, ""},
		{both, "gpt-6-luna"},
		{with(both, "openai"), "gpt-6-luna"},
		{with(both, "anthropic"), "claude-opus-5-6"},
		{Config{AnthropicKey: "a", AnthropicModel: "claude-haiku-5-5"}, "claude-haiku-5-5"},
		{Config{Provider: "openai", AnthropicKey: "a"}, "error"},
		{with(both, "none"), ""},
		{with(both, "other"), "error"},
	} {
		m, err := New(c.config)
		got := ""
		if err != nil {
			got = "error"
		} else if m != nil {
			got = m.Name()
		}
		if got != c.want {
			t.Errorf("%+v: got %q, want %q", c.config, got, c.want)
		}
	}
}
