package config

import "testing"

func TestHardeningDefaults(t *testing.T) {
	c, err := LoadFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxTotalBytes != 2<<30 || c.CreateBytesPerIP != 128<<20 || c.LargeTransfers != 2 || c.DBMaxConns != 10 {
		t.Fatalf("defaults %+v", c)
	}
}

func TestHardeningEnv(t *testing.T) {
	t.Setenv("DEADDROP_MAX_TOTAL_BYTES", "0")
	t.Setenv("DEADDROP_CREATE_BYTES_PER_IP", "1048576")
	t.Setenv("DEADDROP_LARGE_TRANSFERS", "4")
	t.Setenv("DEADDROP_DB_MAX_CONNS", "3")
	c, err := LoadFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxTotalBytes != 0 || c.CreateBytesPerIP != 1<<20 || c.LargeTransfers != 4 || c.DBMaxConns != 3 {
		t.Fatalf("env %+v", c)
	}
	t.Setenv("DEADDROP_LARGE_TRANSFERS", "-1")
	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("negative value accepted")
	}
}
