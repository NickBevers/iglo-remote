package shrink

import (
	"testing"
	"time"
)

func TestFileIdentitySameIgnoresTimeZone(t *testing.T) {
	at := time.Date(2026, 12, 12, 20, 43, 58, 140580987, time.UTC)
	stored := fileIdentity{Bytes: 40000000, Inode: 8557849, Modified: at}
	stat := fileIdentity{Bytes: 40000000, Inode: 8557849, Modified: at.In(time.FixedZone("local", 0))}
	if stored == stat {
		t.Skip("this platform shares the zone pointer; the == trap does not show here")
	}
	if !stored.same(stat) {
		t.Fatal("same instant in another zone should match")
	}
	stat.Bytes++
	if stored.same(stat) {
		t.Fatal("a different size should not match")
	}
}
