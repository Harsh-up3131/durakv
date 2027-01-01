package server

import (
	"testing"

	"github.com/Harsh-up3131/durakv/internal/aof"
	"github.com/Harsh-up3131/durakv/internal/resp"
)

// Everything a client may store must fit in a log record.
func TestClientLimitsFitInLog(t *testing.T) {
	if maxKeyBytes > aof.MaxKeyBytes {
		t.Errorf("clients may use keys of %d bytes, but the log allows %d", maxKeyBytes, aof.MaxKeyBytes)
	}
	if resp.MaxArgBytes > aof.MaxValueBytes {
		t.Errorf("clients may use values of %d bytes, but the log allows %d", resp.MaxArgBytes, aof.MaxValueBytes)
	}
}
