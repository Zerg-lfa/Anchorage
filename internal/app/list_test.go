package app

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListCompression(t *testing.T) {
	for _, tc := range []struct {
		encoding   string
		size       int
		compressed bool
	}{
		{"", 5000, false}, {"gzip;q=0", 5000, false}, {"br, gzip;q=0.5", 5000, true}, {"gzip", 100, false}, {"gzip", 5000, true},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept-Encoding", tc.encoding)
		w := httptest.NewRecorder()
		w.Header().Add("Vary", "Origin")
		v := map[string]string{"value": strings.Repeat("a", tc.size)}
		WriteList(w, r, v)
		if (w.Header().Get("Content-Encoding") == "gzip") != tc.compressed || strings.Join(w.Header().Values("Vary"), ",") != "Origin,Accept-Encoding" || w.Header().Get("Content-Type") != "application/json" {
			t.Fatal(tc, w.Header())
		}
		var body io.Reader = w.Body
		if tc.compressed {
			z, err := gzip.NewReader(body)
			if err != nil {
				t.Fatal(err)
			}
			defer z.Close()
			body = z
		}
		got, err := io.ReadAll(body)
		want := httptest.NewRecorder()
		WriteJSON(want, 200, v)
		if err != nil || !bytes.Equal(got, want.Body.Bytes()) {
			t.Fatal(tc, err)
		}
	}
}
