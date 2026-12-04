package uemclient

import (
	"context"
	"os"
	"testing"
)

func TestEncryptChenyaoPwd(t *testing.T) {
	enc, err := encryptChenyaoPwd("cncyTech")
	if err != nil {
		t.Fatalf("encryptChenyaoPwd failed: %v", err)
	}
	if len(enc) < 100 {
		t.Fatalf("unexpected RSA ciphertext length: %d", len(enc))
	}
}

func TestLiveFetchDebug(t *testing.T) {
	if os.Getenv("LIVE_UEM_TEST") != "1" {
		t.Skip("skipping live UEM server test (set LIVE_UEM_TEST=1 to run)")
	}
	res, err := TryAutoFetchCancelPassword(context.Background(), FetchRequest{
		ServerURL:     "https://172.16.10.146:443",
		AdminUser:     "admin",
		AdminPass:     "Cncy@1218",
		TargetAccount: "test",
		DeviceSerial:  "10AF320KYN001KL",
		DeviceModel:   "V2444A",
	}, func(m string) {
		t.Log(m)
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !res.Success || res.CancelPassword == "" {
		t.Fatalf("expected cancelPassword, got: %+v", res)
	}
	t.Logf("LIVE FETCH OK: cancelPassword=%s", res.CancelPassword)
}
