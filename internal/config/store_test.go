package config

import "testing"

func TestStoreCRUDAndSecretPreservation(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if st.AdminToken() == "" {
		t.Fatal("expected generated admin token")
	}

	c, err := st.Create(Connection{
		Name:            "加州主控",
		ClientID:        "admin.c.yuanlazy",
		ClientSecret:    "super-secret-xyz",
		APIURL:          "https://frpp.linkzen.cc:443",
		RPCURL:          "wss://frpp.linkzen.cc:443",
		AutoStart:       true,
		WatchdogEnabled: true,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if c.WatchdogTimeoutS != 45 {
		t.Fatalf("expected default watchdog timeout 45, got %d", c.WatchdogTimeoutS)
	}

	// Update without providing secret should keep existing secret.
	updated, err := st.Update(c.ID, Connection{
		Name:            "加州主控-更新",
		ClientID:        c.ClientID,
		APIURL:          c.APIURL,
		RPCURL:          c.RPCURL,
		WatchdogEnabled: true,
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if updated.ClientSecret != "super-secret-xyz" {
		t.Fatalf("secret should be preserved, got %q", updated.ClientSecret)
	}

	// Reload from disk.
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("re-open failed: %v", err)
	}
	got, ok := st2.Get(c.ID)
	if !ok || got.Name != "加州主控-更新" {
		t.Fatalf("reloaded mismatch: ok=%v got=%+v", ok, got)
	}

	if err := st2.Delete(c.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if len(st2.List()) != 0 {
		t.Fatal("expected empty list after delete")
	}
}
