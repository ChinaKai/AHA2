//go:build !windows

package hardware

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStreamADBCopiesStdoutAndStopsOnWriterError(t *testing.T) {
	executable, logPath := fakeADB(t, `if [ "$1" = "connect" ]; then echo "connected to $2"; exit 0; fi
if [ "$1" = "-s" ] && [ "$3" = "get-state" ]; then echo device; exit 0; fi
if [ "$1" = "-s" ] && [ "$2" = "192.0.2.44:5555" ] && [ "$3" = "exec-out" ]; then
  printf '\211PNG\r\n\032\n'; head -c 200000 /dev/zero; printf 'warn' >&2; exit 0
fi`)
	var output bytes.Buffer
	result, err := streamADBWithExecutable(context.Background(), executable, ADBStreamTCP, "192.0.2.44:5555", []string{"exec-out", "screencap", "-p"}, &output, 5*time.Second)
	if err != nil || result.ExitCode != 0 || output.Len() != 8+200000 || !bytes.HasPrefix(output.Bytes(), []byte("\x89PNG")) || string(result.Stderr) != "warn" {
		t.Fatalf("result=%#v err=%v bytes=%d", result, err, output.Len())
	}
	assertNoHostADBCommands(t, adbCalls(t, logPath), "mdns", "pair", "kill-server")
	limit := &failingWriter{limit: 1024}
	if _, err := streamADBWithExecutable(context.Background(), executable, ADBStreamTCP, "192.0.2.44:5555", []string{"exec-out", "screencap", "-p"}, limit, 5*time.Second); !errors.Is(err, errWriterFull) {
		t.Fatalf("writer error was not returned: %v", err)
	}
}

func TestStreamADBInputStreamsStdinToDevice(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "pushed.bin")
	executable, logPath := fakeADB(t, `if [ "$1" = "connect" ]; then echo "connected to $2"; exit 0; fi
if [ "$1" = "-s" ] && [ "$3" = "get-state" ]; then echo device; exit 0; fi
if [ "$1" = "-s" ] && [ "$2" = "192.0.2.44:5555" ] && [ "$3" = "exec-in" ]; then
  cat > "`+dest+`"; exit 0
fi`)
	payload := []byte{0x00, 0x01, 'A', 'D', 'B', 0xff, '\n'}
	result, err := streamADBWithIO(context.Background(), executable, ADBStreamTCP, "192.0.2.44:5555", []string{"exec-in", "cat > '/data/local/tmp/pushed.bin'"}, bytes.NewReader(payload), nil, 5*time.Second)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("result=%#v err=%v", result, err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("pushed bytes=%x err=%v", got, err)
	}
	assertNoHostADBCommands(t, adbCalls(t, logPath), "mdns", "pair", "kill-server")
}

var errWriterFull = errors.New("writer full")

type failingWriter struct {
	limit int
	count int
}

func (writer *failingWriter) Write(data []byte) (int, error) {
	if writer.count+len(data) > writer.limit {
		return 0, errWriterFull
	}
	writer.count += len(data)
	return len(data), nil
}
