package controlplane

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

// ForgeStruck: the Merge queue page reads the merge queue service's
// /status.json and passes the page's buttons (priority, and Martyn's ok)
// to it. MACHINIST_MERGE_QUEUE_URL is the service's base URL on the LAN,
// such as http://10.50.0.58:8090; MACHINIST_MERGE_QUEUE_TOKEN_FILE holds
// the shared action token. The browser never sees the token: this server
// adds it after its own sign-in, and only an admin may act.
const (
	mergeQueueURLEnv   = "MACHINIST_MERGE_QUEUE_URL"
	mergeQueueTokenEnv = "MACHINIST_MERGE_QUEUE_TOKEN_FILE"
	mergeQueueMaxBody  = 4 << 20
)

var mergeQueueSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

var mergeQueueClient = &http.Client{Timeout: 10 * time.Second}

func mergeQueueBase() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv(mergeQueueURLEnv)), "/")
}

// mergeQueueStatus serves GET /api/v1/merge-queue: the service's view, or
// {"configured": false} when no service is set.
func (s *Server) mergeQueueStatus(w http.ResponseWriter, r *http.Request, _ string) {
	base := mergeQueueBase()
	if base == "" {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false})
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, base+"/status.json", nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	resp, err := mergeQueueClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("merge queue service: %w", err))
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, mergeQueueMaxBody))
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("merge queue service: %w", err))
		return
	}
	if resp.StatusCode != http.StatusOK {
		writeError(w, http.StatusBadGateway, fmt.Errorf("merge queue service answered %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
		return
	}
	var view json.RawMessage
	if err := json.Unmarshal(body, &view); err != nil {
		writeError(w, http.StatusBadGateway, errors.New("merge queue service sent something that isn't JSON"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "view": view})
}

// mergeQueueAction serves POST /api/v1/merge-queue/{n}/{kind}: kind is
// priority, unpriority or ok (with {"sha": head commit}).
func (s *Server) mergeQueueAction(w http.ResponseWriter, r *http.Request, who string) {
	base := mergeQueueBase()
	if base == "" {
		writeError(w, http.StatusNotFound, errors.New("no merge queue service is set"))
		return
	}
	kind, n := r.PathValue("kind"), r.PathValue("n")
	if kind != "priority" && kind != "unpriority" && kind != "ok" {
		writeError(w, http.StatusNotFound, fmt.Errorf("unknown action %q", kind))
		return
	}
	if strings.Trim(n, "0123456789") != "" || n == "" || len(n) > 9 {
		writeError(w, http.StatusBadRequest, errors.New("bad pull request number"))
		return
	}
	var request struct {
		SHA string `json:"sha"`
	}
	if !decodeJSON(w, r, 4096, &request) {
		return
	}
	if kind == "ok" && !mergeQueueSHA.MatchString(request.SHA) {
		writeError(w, http.StatusBadRequest, errors.New("an ok needs the 40-character head commit it is given at"))
		return
	}
	tokenFile := strings.TrimSpace(os.Getenv(mergeQueueTokenEnv))
	if tokenFile == "" {
		writeError(w, http.StatusForbidden, errors.New("the merge queue page is read-only: no action token is set"))
		return
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("cannot read the merge queue action token"))
		return
	}
	by := strings.Map(func(c rune) rune {
		if c == '\n' || c == '\r' || c == '`' || c == '<' || c == '>' {
			return -1
		}
		return c
	}, who)
	if len(by) > 64 {
		by = by[:64]
	}
	payload, _ := json.Marshal(map[string]string{"by": by, "sha": request.SHA})
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, base+"/pr/"+n+"/"+kind, bytes.NewReader(payload))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := mergeQueueClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("merge queue service: %w", err))
		return
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusAccepted {
		writeError(w, http.StatusBadGateway, fmt.Errorf("merge queue service answered %d: %s", resp.StatusCode, strings.TrimSpace(string(msg))))
		return
	}
	fmt.Fprintf(s.log, "machinist: merge queue: %s asked for %s on #%s\n", by, kind, n)
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": true})
}
