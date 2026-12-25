//go:build windows

package desktop

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"testing"
	"time"
	"unicode/utf16"
)

func TestNativeHelperRejectsMalformedTarget(t *testing.T) {
	if os.Getenv("AHA_NATIVE_HELPER_TEST") != "1" {
		t.Skip("opt-in helper smoke test; does not enumerate or access a window")
	}
	p := NativeProvider()
	t.Cleanup(func() { _ = p.(*nativeProvider).Close() })
	if supported, reason := p.Support(); !supported {
		t.Fatalf("helper unavailable: %s", reason)
	}
	_, err := p.(ForegroundProvider).ObserveForeground(context.Background(), Window{ID: "invalid-fixture-id"})
	if err == nil {
		t.Fatal("helper did not reject malformed target")
	}
}

func TestNativeEncodedCommand(t *testing.T) {
	script := "Write-Output '\u4e2d\u6587'"
	data, err := base64.StdEncoding.DecodeString(encodeNativeCommand(script))
	if err != nil {
		t.Fatal(err)
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(data[i*2:])
	}
	if string(utf16.Decode(units)) != script {
		t.Fatal("script encoding changed content")
	}
	if len(encodeNativeCommand(nativeBootstrap)) > 24000 {
		t.Fatal("bootstrap approaches Windows command-line size limit")
	}
}

// Start the real bootstrap and verify framing without calling a desktop
// operation. Run in a disposable package build tree with desktop_precompiled
// to exercise the embedded assembly, or without the tag for the source path.
func TestNativeReadOnlyBootstrap(t *testing.T) {
	if os.Getenv("AHA_NATIVE_BOOTSTRAP_TEST") != "1" {
		t.Skip("opt-in, handshake and invalid operation only")
	}
	_, pool := nativeTestPool(t, nativeWorkerIdle)
	ctx, cancel := context.WithTimeout(context.Background(), operationTTL)
	defer cancel()
	started := time.Now()
	w, err := pool.start(ctx, standardWorkerSource, "capture")
	if err != nil {
		t.Fatal(err)
	}
	defer w.stop()
	t.Logf("precompiled=%t setup=%v", len(pool.image) > 0, time.Since(started))
	got, err := w.exchange(ctx, []byte(`{"id":1,"request":{"operation":"fixture_unknown"}}`), 1)
	if err != nil || string(got) != `{"ok":false,"error":"invalid_request"}` {
		t.Fatal("unexpected protocol response", err)
	}
}
