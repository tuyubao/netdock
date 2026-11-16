package health

import (
	"context"
	"testing"
)

func TestParseProcNetTCPFindsListeningSockets(t *testing.T) {
	// local_address 0100007F:20FB is 127.0.0.1:8443, state 0A = LISTEN.
	content := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:20FB 00000000:0000 0A 00000000:00000000 00:00000000 00000000   996        0 424242 1 0000000000000000 100 0 0 10 0
   1: 0100007F:20FB 0100007F:9C40 01 00000000:00000000 00:00000000 00000000     0        0 424243 1 0000000000000000 100 0 0 10 0
`
	listeners := parseProcNetTCP([]byte(content), false)
	if len(listeners) != 1 {
		t.Fatalf("listeners = %+v, want exactly the LISTEN row", listeners)
	}
	if listeners[0].Address != "127.0.0.1" || listeners[0].Port != 8443 || !listeners[0].Listening {
		t.Fatalf("listener = %+v, want 127.0.0.1:8443 listening", listeners[0])
	}
	if listeners[0].OwnerUID != 996 {
		t.Fatalf("owner UID = %d, want 996 from the fixture", listeners[0].OwnerUID)
	}
}

func TestProcListenerInspectorFailsClosedWithoutTheTable(t *testing.T) {
	inspector := &ProcListenerInspector{Files: &missingFiles{}}
	if _, err := inspector.List(context.Background()); err == nil {
		t.Fatal("List succeeded without /proc/net/tcp")
	}
}

type missingFiles struct{}

func (missingFiles) ReadFile(string) ([]byte, error) { return nil, errNotExist{} }

type errNotExist struct{}

func (errNotExist) Error() string { return "no such file" }
