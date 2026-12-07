package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCLIAESKeyUsesKerberosOption(t *testing.T) {
	const keySetting = "MANTICORE_CLI_TEST_AES_KEY"
	if key, explicit := os.LookupEnv(keySetting); explicit {
		os.Args = []string{os.Args[0], "--target", "127.0.0.1", "--domain", "EXAMPLE.TEST", "--user", "fixture", "--aes-key", key}
		main()
		return
	}
	for _, tc := range []struct {
		name   string
		digits int
		want   string
	}{
		{"AES-128", 32, "Kerberos requires --spn for an IP target"},
		{"AES-256", 64, "Kerberos requires --spn for an IP target"},
		{"empty", 0, "AES key must be 16 or 32 bytes, got 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCLIAESKeyUsesKerberosOption$")
			cmd.Env = append(os.Environ(), keySetting+"="+strings.Repeat("0", tc.digits))
			out, _ := cmd.CombinedOutput()
			if !strings.Contains(string(out), tc.want) {
				t.Fatalf("CLI output = %s; want %q", out, tc.want)
			}
		})
	}
}
