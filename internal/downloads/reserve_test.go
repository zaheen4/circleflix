package downloads

import (
	"errors"
	"strings"
	"testing"
)

const giB = int64(1) << 30

func TestReserveBytes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		total int64
		want  int64
	}{
		{name: "unknown total uses floor", total: 0, want: giB},
		{name: "negative total uses floor", total: -5, want: giB},
		{name: "small disk floored at 1 GiB", total: 32 * giB, want: giB},
		{name: "100 GiB is 1 percent", total: 100 * giB, want: giB},
		{name: "256 GiB scales", total: 256 * giB, want: 256 * giB / 100},
		{name: "475 GiB scales under cap", total: 475 * giB, want: 475 * giB / 100},
		{name: "2 TiB capped at 5 GiB", total: 2 * 1024 * giB, want: 5 * giB},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ReserveBytes(tt.total); got != tt.want {
				t.Errorf("ReserveBytes(%d) = %d, want %d", tt.total, got, tt.want)
			}
		})
	}
}

func fakeSpace(free, total int64) func(string) (int64, int64, error) {
	return func(string) (int64, int64, error) { return free, total, nil }
}

func TestAssertFitsReserve(t *testing.T) {
	t.Parallel()
	// 100 GiB disk, 10 GiB free -> reserve is 1 GiB, so 9 GiB fits
	// exactly and 9 GiB + 1 byte does not.
	free, err := AssertFits(9*giB, "/library", fakeSpace(10*giB, 100*giB))
	if err != nil {
		t.Fatalf("9 GiB into 10 GiB free (1 GiB reserve) = %v, want fit", err)
	}
	if free != 10*giB {
		t.Errorf("free returned = %d, want %d", free, 10*giB)
	}

	_, err = AssertFits(9*giB+1, "/library", fakeSpace(10*giB, 100*giB))
	var ins *InsufficientSpaceError
	if !errors.As(err, &ins) {
		t.Fatalf("9 GiB + 1 = %v, want InsufficientSpaceError", err)
	}
	if ins.Needed != 9*giB+1 || ins.Free != 10*giB || ins.Reserve != giB {
		t.Errorf("error = %+v, want Needed=%d Free=%d Reserve=%d", ins, 9*giB+1, 10*giB, giB)
	}
	if !strings.Contains(ins.Error(), "kept free") {
		t.Errorf("message %q, want reserve mentioned", ins.Error())
	}

	// Unknown total: floor reserve still applies (tiny free here).
	_, err = AssertFits(100, "/library", fakeSpace(10, 0))
	if !errors.As(err, &ins) {
		t.Fatalf("unknown total = %v, want InsufficientSpaceError", err)
	}
	if ins.Reserve != giB {
		t.Errorf("unknown-total reserve = %d, want floor %d", ins.Reserve, giB)
	}
}
