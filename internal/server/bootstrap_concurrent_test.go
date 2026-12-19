package server

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"anchorage/internal/config"
	"anchorage/internal/store/storetest"
)

func TestBootstrapAdminConcurrent(t *testing.T) {
	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Admin.Password = ""
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- bootstrapAdmin(t.Context(), cfg, st, log)
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if strings.Count(buf.String(), "GENERATED password") != 1 {
		t.Fatal("expected exactly one generated password")
	}
	u, err := st.GetUserByName(t.Context(), cfg.Admin.Username)
	if err != nil || !u.IsAdmin {
		t.Fatalf("missing admin: %v", err)
	}
}
