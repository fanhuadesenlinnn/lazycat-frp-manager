package parser

import "testing"

func TestParseCommandStandard(t *testing.T) {
	cmd := `./frp-panel client -s my-secret-123 -i admin.c.home --api-url https://frpp.linkzen.cc:443 --rpc-url wss://frpp.linkzen.cc:443`
	res, err := ParseCommand(cmd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.ClientID != "admin.c.home" || res.Secret != "my-secret-123" || res.APIURL != "https://frpp.linkzen.cc:443" || res.RPCURL != "wss://frpp.linkzen.cc:443" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(res.Missing) != 0 || !res.SecretDetected {
		t.Fatalf("expected complete result, got %+v", res)
	}
}

func TestParseCommandRejectsShellInjection(t *testing.T) {
	cases := []string{
		`./frp-panel client -i a -s b; rm -rf /`,
		`./frp-panel client -i $(whoami) -s b`,
		`./frp-panel client -i a -s b | cat`,
	}
	for _, tc := range cases {
		if _, err := ParseCommand(tc); err == nil {
			t.Fatalf("expected shell syntax rejection for %q", tc)
		}
	}
}
