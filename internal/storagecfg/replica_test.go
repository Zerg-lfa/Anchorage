package storagecfg

import (
	"context"
	"testing"

	"anchorage/internal/config"
	"anchorage/internal/secrets"
	"anchorage/internal/store/storetest"
)

func TestConcurrentStorageImport(t *testing.T) {
	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Storage.Filesystem.Root = t.TempDir()
	box, err := secrets.New("test-key")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const replicas = 4
	start := make(chan struct{})
	results := make(chan error, replicas)
	for range replicas {
		go func() {
			<-start
			m, err := Start(ctx, Options{Config: cfg, Store: st, Secrets: box})
			if err == nil {
				m.Close()
			}
			results <- err
		}()
	}
	close(start)
	for range replicas {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	list, err := st.ListStorageBackends(ctx)
	if err != nil || len(list) != 1 || !list[0].Active {
		t.Fatalf("backends=%d err=%v", len(list), err)
	}
}
