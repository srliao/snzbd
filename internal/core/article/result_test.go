package article

import (
	"testing"
)

func TestPart(t *testing.T) {
	p := Part{Begin: 716801, End: 1433600}
	if p.Offset() != 716800 || p.Len() != 716800 {
		t.Fatalf("Part%+v: Offset %d Len %d, want 716800 716800", p, p.Offset(), p.Len())
	}
}
