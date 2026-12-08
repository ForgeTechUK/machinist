package controlplane

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheMergeQueuePageReadsTheServiceAndSaysWhenNoneIsSet(t *testing.T) {
	s := &Server{log: io.Discard}
	t.Setenv(mergeQueueURLEnv, "")
	w := httptest.NewRecorder()
	s.mergeQueueStatus(w, httptest.NewRequest(http.MethodGet, "/api/v1/merge-queue", nil), "martyn")
	if !strings.Contains(w.Body.String(), `"configured":false`) {
		t.Fatalf("no service set: %s", w.Body.String())
	}

	queue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"next":[{"n":7,"title":"feat: x","in_next":true}]}`)
	}))
	defer queue.Close()
	t.Setenv(mergeQueueURLEnv, queue.URL+"/")
	w = httptest.NewRecorder()
	s.mergeQueueStatus(w, httptest.NewRequest(http.MethodGet, "/api/v1/merge-queue", nil), "martyn")
	var got struct {
		Configured bool `json:"configured"`
		View       struct {
			Next []struct {
				N int `json:"n"`
			} `json:"next"`
		} `json:"view"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !got.Configured || len(got.View.Next) != 1 || got.View.Next[0].N != 7 {
		t.Fatalf("view = %s (%v)", w.Body.String(), err)
	}
}

func TestAMergeQueueActionCarriesTheTokenAndWhoAsked(t *testing.T) {
	var gotAuth, gotPath, gotBody string
	queue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer queue.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("secret-token-0123456789abcdef0123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(mergeQueueURLEnv, queue.URL)
	t.Setenv(mergeQueueTokenEnv, tokenFile)
	s := &Server{log: io.Discard}

	act := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/v1/merge-queue/{n}/{kind}", func(w http.ResponseWriter, r *http.Request) { s.mergeQueueAction(w, r, "Martyn") })
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	sha := strings.Repeat("b", 40)
	if w := act("/api/v1/merge-queue/12/ok", `{"sha":"`+sha+`"}`); w.Code != http.StatusAccepted {
		t.Fatalf("ok = %d %s", w.Code, w.Body.String())
	}
	if gotAuth != "Bearer secret-token-0123456789abcdef0123" || gotPath != "/pr/12/ok" || !strings.Contains(gotBody, `"by":"Martyn"`) || !strings.Contains(gotBody, sha) {
		t.Fatalf("sent auth %q path %q body %s", gotAuth, gotPath, gotBody)
	}
	for _, bad := range []struct{ path, body string }{
		{"/api/v1/merge-queue/12/ok", `{}`},
		{"/api/v1/merge-queue/12/merge", `{}`},
		{"/api/v1/merge-queue/1x/priority", `{}`},
	} {
		gotPath = ""
		if w := act(bad.path, bad.body); w.Code == http.StatusAccepted || gotPath != "" {
			t.Errorf("%s %s reached the queue (%d)", bad.path, bad.body, w.Code)
		}
	}

	t.Setenv(mergeQueueTokenEnv, "")
	if w := act("/api/v1/merge-queue/12/priority", `{}`); w.Code != http.StatusForbidden {
		t.Fatalf("with no token the page must be read-only, got %d", w.Code)
	}
}
