package world

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/himanishpuri/twoways/internal/lang"
)

// serve runs f behind Handler and returns a client for it.
func serve(t *testing.T, f *Fake) Client {
	t.Helper()
	srv := httptest.NewServer(Handler(f))
	t.Cleanup(srv.Close)
	return Client{URL: srv.URL}
}

func charge(key string, total int64) (string, lang.Kind, string, []lang.Value) {
	return key, lang.Step, "payments.charge", []lang.Value{"o-1001", total}
}

func TestHTTP(t *testing.T) {
	t.Run("step is deduped by key", func(t *testing.T) {
		f := NewFake(nil, nil)
		c := serve(t, f)
		first, err := c.Do(charge("run/1", 100))
		if err != nil {
			t.Fatal(err)
		}
		second, err := c.Do(charge("run/1", 100))
		if err != nil {
			t.Fatal(err)
		}
		if first != second || first != "payments.charge:ok" {
			t.Fatalf("results %v and %v, want both payments.charge:ok", first, second)
		}
		if f.Deduped != 1 || len(f.Log) != 1 {
			t.Fatalf("%d deduped and %d entries, want 1 and 1", f.Deduped, len(f.Log))
		}
	})

	t.Run("reused key reports the same error as memory", func(t *testing.T) {
		f := NewFake(nil, nil)
		c := serve(t, f)
		if _, err := c.Do(charge("run/1", 100)); err != nil {
			t.Fatal(err)
		}
		_, err := c.Do(charge("run/1", 200))
		if err == nil {
			t.Fatal("no error for a reused key with different arguments")
		}
		if want := memoryError(charge("run/1", 200)); err.Error() != want {
			t.Fatalf("error %q, want %q", err, want)
		}
	})

	t.Run("wait is never deduped", func(t *testing.T) {
		f := NewFake(nil, nil)
		c := serve(t, f)
		for range 2 {
			ok, err := c.Do("run/1", lang.Wait, "manager.approve", []lang.Value{"r1", int64(25)})
			if err != nil {
				t.Fatal(err)
			}
			if ok != true {
				t.Fatalf("answer %v, want true", ok)
			}
		}
		if f.Deduped != 0 || len(f.Log) != 2 {
			t.Fatalf("%d deduped and %d entries, want 0 and 2", f.Deduped, len(f.Log))
		}
	})

	t.Run("bad request is rejected", func(t *testing.T) {
		c := serve(t, NewFake(nil, nil))
		resp, err := http.Post(c.URL+"/do", "application/json", strings.NewReader(`{"key":"run/1"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", resp.StatusCode)
		}
	})

	t.Run("log is served as sent", func(t *testing.T) {
		f := NewFake(nil, nil)
		c := serve(t, f)
		if _, err := c.Do(charge("run/1", 100)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Do("run/2", lang.Wait, "manager.approve", []lang.Value{"r1", int64(25)}); err != nil {
			t.Fatal(err)
		}
		got, err := c.Log()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, f.Log) {
			t.Fatalf("log %v, want %v", got, f.Log)
		}
	})
}

// memoryError is the error a Fake gives for a call whose key was already used
// with other arguments.
func memoryError(key string, kind lang.Kind, label string, args []lang.Value) string {
	f := NewFake(nil, nil)
	f.Do("run/1", lang.Step, "payments.charge", []lang.Value{"o-1001", int64(100)})
	_, err := f.Do(key, kind, label, args)
	return err.Error()
}
