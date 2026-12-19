package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
)

func TestOpenAIBackendMemorySettings(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		body         string
		wantEnabled  bool
		wantOptedOut *bool
		wantErr      bool
		wantInvalid  bool
	}{
		{
			name:         "enabled true with opted_out",
			status:       http.StatusOK,
			body:         `{"settings":{"m3m":true,"m3m_opted_out":false}}`,
			wantEnabled:  true,
			wantOptedOut: boolPtr(false),
		},
		{
			name:        "enabled false without opted_out",
			status:      http.StatusOK,
			body:        `{"settings":{"m3m":false}}`,
			wantEnabled: false,
		},
		{
			name:    "missing m3m field fails explicitly",
			status:  http.StatusOK,
			body:    `{"settings":{"image_gen_enabled":true}}`,
			wantErr: true,
		},
		{
			name:        "401 returns ErrTokenInvalidated",
			status:      http.StatusUnauthorized,
			body:        `{"detail":"Unauthorized"}`,
			wantErr:     true,
			wantInvalid: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth, gotAccountID, gotTargetPath string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.RequestURI()
				gotAuth = r.Header.Get("Authorization")
				gotAccountID = r.Header.Get("ChatGPT-Account-ID")
				gotTargetPath = r.Header.Get("X-OpenAI-Target-Path")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			client := NewOpenAIBackendAPI("tok-123", "", prepareProvider{}, &config.Config{}).
				WithAccountID("acct-abc").
				WithBaseURL(server.URL)

			got, err := client.MemorySettings(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantInvalid && !errors.Is(err, ErrTokenInvalidated) {
				t.Fatalf("err = %v, want ErrTokenInvalidated", err)
			}
			if gotMethod != http.MethodGet || gotPath != "/backend-api/settings/user" {
				t.Fatalf("request = %s %s", gotMethod, gotPath)
			}
			if gotAuth != "Bearer tok-123" || gotAccountID != "acct-abc" || gotTargetPath != "/backend-api/settings/user" {
				t.Fatalf("headers auth=%q acct=%q target=%q", gotAuth, gotAccountID, gotTargetPath)
			}
			if tc.wantErr {
				return
			}
			if got.MemoryEnabled != tc.wantEnabled {
				t.Fatalf("MemoryEnabled = %v, want %v", got.MemoryEnabled, tc.wantEnabled)
			}
			if (got.MemoryOptedOut == nil) != (tc.wantOptedOut == nil) || (tc.wantOptedOut != nil && *got.MemoryOptedOut != *tc.wantOptedOut) {
				t.Fatalf("MemoryOptedOut = %v, want %v", got.MemoryOptedOut, tc.wantOptedOut)
			}
		})
	}
}

func TestOpenAIBackendSetMemoryEnabled(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		wantURI := "/backend-api/settings/account_user_setting?feature=m3m&value=false"
		if enabled {
			wantURI = "/backend-api/settings/account_user_setting?feature=m3m&value=true"
		}
		var gotMethod, gotURI, gotContentType, gotTargetPath, gotAccountID string
		var gotBody []byte
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotURI = r.URL.RequestURI()
			gotContentType = r.Header.Get("Content-Type")
			gotTargetPath = r.Header.Get("X-OpenAI-Target-Path")
			gotAccountID = r.Header.Get("ChatGPT-Account-ID")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"m3m":false}`))
		}))

		client := NewOpenAIBackendAPI("tok-set", "", prepareProvider{}, &config.Config{}).
			WithAccountID("acct-set").
			WithBaseURL(server.URL)

		err := client.SetMemoryEnabled(context.Background(), enabled)
		server.Close()
		if err != nil {
			t.Fatalf("enabled=%v: SetMemoryEnabled err=%v", enabled, err)
		}
		if gotMethod != http.MethodPatch || gotURI != wantURI {
			t.Fatalf("request = %s %s, want PATCH %s", gotMethod, gotURI, wantURI)
		}
		if len(gotBody) != 0 {
			t.Fatalf("expected empty request body, got %q", string(gotBody))
		}
		if gotContentType != "" {
			t.Fatalf("expected no Content-Type header, got %q", gotContentType)
		}
		if gotTargetPath != "/backend-api/settings/account_user_setting" || gotAccountID != "acct-set" {
			t.Fatalf("target=%q acct=%q", gotTargetPath, gotAccountID)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"Unauthorized"}`))
	}))
	defer server.Close()
	client := NewOpenAIBackendAPI("tok-expired", "", prepareProvider{}, &config.Config{}).WithBaseURL(server.URL)
	if err := client.SetMemoryEnabled(context.Background(), false); !errors.Is(err, ErrTokenInvalidated) {
		t.Fatalf("err = %v, want ErrTokenInvalidated", err)
	}
}

func TestOpenAIBackendClearConversations(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantErr     bool
		wantInvalid bool
	}{
		{name: "success true", status: http.StatusOK, body: `{"success":true}`},
		{name: "empty 200", status: http.StatusOK, body: ``},
		{name: "success false rejected", status: http.StatusOK, body: `{"success":false}`, wantErr: true},
		{name: "401 invalidated", status: http.StatusUnauthorized, body: `{"detail":"Unauthorized"}`, wantErr: true, wantInvalid: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotURI, gotContentType, gotAccountID string
			var gotPayload map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotURI = r.URL.RequestURI()
				gotContentType = r.Header.Get("Content-Type")
				gotAccountID = r.Header.Get("ChatGPT-Account-ID")
				_ = json.NewDecoder(r.Body).Decode(&gotPayload)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			client := NewOpenAIBackendAPI("tok-clear", "", prepareProvider{}, &config.Config{}).
				WithAccountID("acct-clear").
				WithBaseURL(server.URL)

			err := client.ClearConversations(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantInvalid && !errors.Is(err, ErrTokenInvalidated) {
				t.Fatalf("err = %v, want ErrTokenInvalidated", err)
			}
			if gotMethod != http.MethodPatch || gotURI != "/backend-api/conversations" {
				t.Fatalf("request = %s %s", gotMethod, gotURI)
			}
			if gotContentType != "application/json" || gotAccountID != "acct-clear" {
				t.Fatalf("content-type=%q acct=%q", gotContentType, gotAccountID)
			}
			if v, ok := gotPayload["is_visible"].(bool); !ok || v {
				t.Fatalf("payload = %+v, want is_visible=false", gotPayload)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }
