package world

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/himanishpuri/twoways/internal/lang"
)

// httpClient is shared by every Client.
var httpClient = &http.Client{Timeout: 10 * time.Second}

// Handler serves a Fake over HTTP so that a workflow in another process can
// call it. POST /do performs one call; GET /log returns the log.
func Handler(f *Fake) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/do":
			b, err := io.ReadAll(r.Body)
			if err != nil {
				write(rw, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			key, kind, label, args, err := decodeCall(b)
			if err != nil {
				write(rw, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			v, err := f.Do(key, kind, label, args)
			if err != nil {
				write(rw, http.StatusConflict, map[string]any{"error": err.Error()})
				return
			}
			write(rw, http.StatusOK, map[string]any{"result": v})
		case r.Method == http.MethodGet && r.URL.Path == "/log":
			var buf bytes.Buffer
			buf.WriteByte('[')
			for i, e := range f.copyLog() {
				if i > 0 {
					buf.WriteByte(',')
				}
				buf.Write(e.Encode())
			}
			buf.WriteByte(']')
			rw.Header().Set("Content-Type", "application/json")
			rw.Write(buf.Bytes())
		default:
			http.NotFound(rw, r)
		}
	})
}

func write(rw http.ResponseWriter, code int, v lang.Value) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(code)
	rw.Write(lang.Encode(v))
}

// decodeCall reads a request body written by Client.
func decodeCall(b []byte) (key string, kind lang.Kind, label string, args []lang.Value, err error) {
	v, err := lang.DecodeValue(b)
	if err != nil {
		return "", "", "", nil, err
	}
	r, ok := v.(map[string]any)
	if !ok {
		return "", "", "", nil, errors.New("call is not an object")
	}
	key, okKey := r["key"].(string)
	kindString, okKind := r["kind"].(string)
	label, okLabel := r["label"].(string)
	args, okArgs := r["args"].([]any)
	kind = lang.Kind(kindString)
	if !okKey || !okKind || !okLabel || !okArgs || (kind != lang.Step && kind != lang.Wait) {
		return "", "", "", nil, errors.New("call needs key, kind, label and args")
	}
	return key, kind, label, args, nil
}

// copyLog returns the log so that it can be read safely while calls arrive.
func (f *Fake) copyLog() []Entry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Entry(nil), f.Log...)
}

// Client calls a world served by Handler.
type Client struct{ URL string }

// Do performs one call in the serving process.
func (c Client) Do(key string, kind lang.Kind, label string, args []lang.Value) (lang.Value, error) {
	body := lang.Encode(map[string]any{"key": key, "kind": string(kind), "label": label, "args": list(args)})
	code, b, err := c.roundTrip(http.MethodPost, "/do", body)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		var reply struct {
			Error string `json:"error"`
		}
		if code == http.StatusConflict && json.Unmarshal(b, &reply) == nil && reply.Error != "" {
			return nil, errors.New(reply.Error)
		}
		return nil, fmt.Errorf("%s: %s", http.StatusText(code), strings.TrimSpace(string(b)))
	}
	v, err := lang.DecodeValue(b)
	if err != nil {
		return nil, err
	}
	r, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("reply is not an object")
	}
	return r["result"], nil
}

// Log returns the calls the serving world has received.
func (c Client) Log() ([]Entry, error) {
	code, b, err := c.roundTrip(http.MethodGet, "/log", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", http.StatusText(code), strings.TrimSpace(string(b)))
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	log := make([]Entry, len(raw))
	for i, r := range raw {
		if log[i], err = DecodeEntry(r); err != nil {
			return nil, err
		}
	}
	return log, nil
}

func (c Client) roundTrip(method, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequest(method, c.URL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, b, nil
}
