package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"testing"
	"testing/quick"
)

func TestGenerateMode1ZeroSectorLBAZero(t *testing.T) {
	const wantSHA = "b2c91211b98919e43eb75d5d1eba18821c607badf31e60af4d166883a96cd68f"
	sec := generateMode1ZeroSector(0)
	sum := sha256.Sum256(sec[:])
	if got := hex.EncodeToString(sum[:]); got != wantSHA {
		t.Fatalf("generateMode1ZeroSector(0) sha256 = %s; want %s", got, wantSHA)
	}
}

func TestGenerateLeadoutSectorLBA0(t *testing.T) {
	sec := generateLeadoutSector(0)
	Scramble(&sec)
	for i := 0; i < SyncLen; i++ {
		if sec[i] != Sync[i] {
			t.Fatalf("sync byte %d = 0x%02x; want 0x%02x", i, sec[i], Sync[i])
		}
	}
	if sec[12] != 0x00 || sec[13] != 0x02 || sec[14] != 0x00 {
		t.Fatalf("BCD MSF = %02x %02x %02x; want 00 02 00", sec[12], sec[13], sec[14])
	}
	if sec[15] != 0x00 {
		t.Fatalf("mode byte = 0x%02x; want 0x00", sec[15])
	}
}

// synthDiscRaw builds a minimal disc and constructs BuildParams directly.
// Builder unit tests need BuildParams; other tests should use synthDisc(t, SynthOpts{}).
func synthDiscRaw(t *testing.T, mainSectors int, writeOffsetBytes int, leadoutSectors int32, modeByte byte, modeStr string) ([]byte, []byte, BuildParams) {
	t.Helper()
	disc := synthDisc(t, SynthOpts{
		MainSectors: mainSectors, WriteOffset: writeOffsetBytes,
		LeadoutSectors: leadoutSectors, Mode: modeStr, ModeByte: modeByte,
	})
	params := BuildParams{
		LeadinLBA: disc.LeadinLBA, WriteOffsetBytes: writeOffsetBytes,
		ScramSize: int64(len(disc.Scram)), BinFirstLBA: 0,
		BinSectorCount: int32(mainSectors),
		Tracks:         []Track{{Number: 1, Mode: modeStr, FirstLBA: 0, Size: int64(mainSectors) * SectorSize}},
	}
	return disc.Bin, disc.Scram, params
}

// writeAt copies src into dst[at:], clipping if at < 0 or at+len > len(dst).
func writeAt(dst []byte, at int64, src []byte) {
	if at >= int64(len(dst)) {
		return
	}
	srcStart := int64(0)
	if at < 0 {
		srcStart = -at
		at = 0
	}
	if srcStart >= int64(len(src)) {
		return
	}
	n := int64(len(src)) - srcStart
	if at+n > int64(len(dst)) {
		n = int64(len(dst)) - at
	}
	copy(dst[at:at+n], src[srcStart:srcStart+n])
}

func lbaToBCDMSF(lba int32) (byte, byte, byte) {
	v := lba + 150
	m := v / (60 * 75)
	v -= m * 60 * 75
	s := v / 75
	f := v - s*75
	enc := func(n int32) byte { return byte(n/10*16 + n%10) }
	return enc(m), enc(s), enc(f)
}

func TestBuilderCleanRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name        string
		modeByte    byte
		modeStr     string
		writeOffset int
	}{
		{"mode1-neg-offset", 0x01, "MODE1/2352", -48},
		{"mode1-pos-offset", 0x01, "MODE1/2352", 48},
		{"mode2-neg-offset", 0x02, "MODE2/2352", -48},
		{"mode1-neg-offset-one-sector", 0x01, "MODE1/2352", -SectorSize},
		{"mode1-neg-offset-multi-sector", 0x01, "MODE1/2352", -2588},
		{"mode1-neg-offset-max", 0x01, "MODE1/2352", -2 * SectorSize},
		{"mode1-pos-offset-multi-sector", 0x01, "MODE1/2352", 2588},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, scram, params := synthDiscRaw(t, 100, tc.writeOffset, 10, tc.modeByte, tc.modeStr)
			var hat bytes.Buffer
			var deltaBuf bytes.Buffer
			enc := NewDeltaEncoder(&deltaBuf)
			errs, mismatched, _, err := BuildEpsilonHat(&hat, params, bytes.NewReader(bin), bytes.NewReader(scram), enc.Append)
			if err != nil {
				t.Fatal(err)
			}
			count, _ := enc.Close()
			if len(errs) != 0 || mismatched != 0 || count != 0 {
				t.Fatalf("got %d error sectors / %d mismatched / %d delta records, want 0", len(errs), mismatched, count)
			}
			if int64(hat.Len()) != params.ScramSize {
				t.Fatalf("ε̂ size %d != scramSize %d", hat.Len(), params.ScramSize)
			}
			if !bytes.Equal(hat.Bytes(), scram) {
				t.Fatal("ε̂ != scram")
			}
		})
	}
}

func TestBuildEpsilonHatNoPanicAcrossOffsetRange(t *testing.T) {
	offsets := []int{-4704, -3000, -2353, -2352, -2351, -1000, -48, 0, 48, 1000, 2351, 2352, 2353, 3000, 4704}
	for _, off := range offsets {
		off := off
		t.Run(fmt.Sprintf("offset=%d", off), func(t *testing.T) {
			bin, scram, params := synthDiscRaw(t, 100, off, 10, 0x01, "MODE1/2352")
			var hat bytes.Buffer
			_, _, _, err := BuildEpsilonHat(&hat, params, bytes.NewReader(bin), bytes.NewReader(scram), nil)
			if err != nil {
				t.Fatalf("offset %d: %v", off, err)
			}
			if int64(hat.Len()) != params.ScramSize {
				t.Fatalf("offset %d: ε̂ size %d != scramSize %d", off, hat.Len(), params.ScramSize)
			}
		})
	}
}

// TestBuildEpsilonHatPropertyOffsetRange complements the deterministic
// boundary coverage above by drawing random offsets from
// [-2*SectorSize, +2*SectorSize] — the full range
// validateSyncCandidate accepts. Property: every offset in that range
// produces output of size ScramSize without panic.
func TestBuildEpsilonHatPropertyOffsetRange(t *testing.T) {
	check := func(seed int64) bool {
		r := rand.New(rand.NewSource(seed))
		off := r.Intn(4*SectorSize+1) - 2*SectorSize // [-4704, +4704]
		bin, scram, params := synthDiscRaw(t, 100, off, 10, 0x01, "MODE1/2352")
		var hat bytes.Buffer
		_, _, _, err := BuildEpsilonHat(&hat, params, bytes.NewReader(bin), bytes.NewReader(scram), nil)
		return err == nil && int64(hat.Len()) == params.ScramSize
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 200}); err != nil {
		t.Fatal(err)
	}
}

func TestBuilderDetectsErrorSector(t *testing.T) {
	bin, scram, params := synthDiscRaw(t, 100, 0, 10, 0x01, "MODE1/2352")
	scram[(150+2)*SectorSize+200] ^= 0xFF
	var hat bytes.Buffer
	errs, mismatched, _, err := BuildEpsilonHat(&hat, params, bytes.NewReader(bin), bytes.NewReader(scram), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 1 || errs[0] != 2 {
		t.Fatalf("got error sectors %v, want [2]", errs)
	}
	if mismatched != 1 {
		t.Fatalf("got mismatched %d, want 1", mismatched)
	}
}

func TestBuilderRefusesAtTooManyMismatches(t *testing.T) {
	bin, scram, params := synthDiscRaw(t, 100, 0, 10, 0x01, "MODE1/2352")
	for i := 0; i < 100; i++ {
		scram[(150+i)*SectorSize+50] ^= 0xFF
	}
	errLBAs, mismatched, _, err := BuildEpsilonHat(io.Discard, params, bytes.NewReader(bin), bytes.NewReader(scram), nil)
	if err != nil {
		t.Fatal("BuildEpsilonHat itself should not error")
	}
	totalDisc := TotalLBAs(params.ScramSize, params.WriteOffsetBytes)
	err = CheckLayoutMismatch(errLBAs, mismatched, totalDisc)
	if err == nil {
		t.Fatal("expected layout-mismatch error")
	}
	var lme *LayoutMismatchError
	if !errors.As(err, &lme) {
		t.Fatalf("error %v is not *LayoutMismatchError", err)
	}
	if lme.MismatchedSectors != 100 {
		t.Errorf("MismatchedSectors = %d, want 100", lme.MismatchedSectors)
	}
	if !strings.Contains(lme.Error(), "100/") {
		t.Errorf("Error() = %q, want 100/ count", lme.Error())
	}
}

func TestRegionAt(t *testing.T) {
	// Two-session disc: audio LBAs 0..199, gap 200..11599, data 11600..11649.
	tracks := []Track{
		{Number: 1, Session: 1, Mode: "AUDIO", FirstLBA: 0, Size: 100 * int64(SectorSize)},
		{Number: 2, Session: 1, Mode: "AUDIO", FirstLBA: 100, Size: 100 * int64(SectorSize)},
		{Number: 3, Session: 2, Mode: "MODE1/2352", FirstLBA: 11600, Size: 50 * int64(SectorSize)},
	}
	gaps := []SessionGap{
		{StartLBA: 200, LeadoutSectors: 6750, LeadinSectors: 4500, PregapSectors: 150},
	}
	cases := []struct {
		name string
		lba  int32
		want region
	}{
		{"leadin", -45150, regionLeadin},
		{"pregap-last", -1, regionPregap},
		{"audio-track-1-start", 0, regionBin},
		{"audio-track-2-end", 199, regionBin},
		{"gap-leadout-start", 200, regionGapLeadout},
		{"gap-leadout-end", 6949, regionGapLeadout},
		{"gap-leadin-start", 6950, regionGapLeadin},
		{"gap-leadin-end", 11449, regionGapLeadin},
		{"gap-pregap-start", 11450, regionGapPregap},
		{"gap-pregap-end", 11599, regionGapPregap},
		{"data-start", 11600, regionBin},
		{"data-end", 11649, regionBin},
		{"trailing-leadout", 11650, regionLeadout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := regionAt(c.lba, tracks, gaps)
			if got != c.want {
				t.Fatalf("regionAt(%d) = %v; want %v", c.lba, got, c.want)
			}
		})
	}
}

func TestDerivedSessionGaps(t *testing.T) {
	t.Run("single-session-no-gaps", func(t *testing.T) {
		tracks := []Track{
			{Session: 1, FirstLBA: 0, Size: 100 * int64(SectorSize)},
			{Session: 1, FirstLBA: 100, Size: 200 * int64(SectorSize)},
		}
		got := derivedSessionGaps(tracks)
		if len(got) != 0 {
			t.Fatalf("expected 0 gaps, got %v", got)
		}
	})

	t.Run("two-session-standard-minima", func(t *testing.T) {
		// Audio: tracks 1..2 covering LBAs 0..199. Gap of 11400 sectors.
		// Data: track 3 at LBA 11600.
		tracks := []Track{
			{Session: 1, FirstLBA: 0, Size: 100 * int64(SectorSize)},
			{Session: 1, FirstLBA: 100, Size: 100 * int64(SectorSize)},
			{Session: 2, FirstLBA: 11600, Size: 50 * int64(SectorSize)},
		}
		got := derivedSessionGaps(tracks)
		if len(got) != 1 {
			t.Fatalf("expected 1 gap, got %d", len(got))
		}
		g := got[0]
		if g.StartLBA != 200 {
			t.Errorf("StartLBA=%d; want 200", g.StartLBA)
		}
		if g.PregapSectors != 150 {
			t.Errorf("PregapSectors=%d; want 150", g.PregapSectors)
		}
		if g.LeadinSectors != 4500 {
			t.Errorf("LeadinSectors=%d; want 4500", g.LeadinSectors)
		}
		if g.LeadoutSectors != 11400-4500-150 {
			t.Errorf("LeadoutSectors=%d; want %d", g.LeadoutSectors, 11400-4500-150)
		}
	})

	t.Run("two-session-extra-slack-goes-to-leadout", func(t *testing.T) {
		// Total gap = 13000 sectors (1600 over the minimum). Lead-in
		// and pregap stay at the minima; lead-out absorbs the slack.
		tracks := []Track{
			{Session: 1, FirstLBA: 0, Size: 200 * int64(SectorSize)},
			{Session: 2, FirstLBA: 13200, Size: 50 * int64(SectorSize)},
		}
		got := derivedSessionGaps(tracks)
		if len(got) != 1 {
			t.Fatalf("expected 1 gap, got %d", len(got))
		}
		g := got[0]
		if g.PregapSectors != 150 {
			t.Errorf("PregapSectors=%d; want 150", g.PregapSectors)
		}
		if g.LeadinSectors != 4500 {
			t.Errorf("LeadinSectors=%d; want 4500", g.LeadinSectors)
		}
		if g.LeadoutSectors != 13000-4500-150 {
			t.Errorf("LeadoutSectors=%d; want %d", g.LeadoutSectors, 13000-4500-150)
		}
	})
}

func TestBuilderPositiveWriteOffsetLeadingBytes(t *testing.T) {
	for _, wo := range []int{48, 2588} {
		t.Run(fmt.Sprintf("offset=%d", wo), func(t *testing.T) {
			bin, scram, params := synthDiscRaw(t, 10, wo, 5, 0x01, "MODE1/2352")
			// Put non-zero bytes in [0, wo) and cross the boundary at wo.
			scram[0] = 0xAA
			scram[wo-1] = 0xBB
			scram[wo] ^= 0xFF

			var hat bytes.Buffer
			var deltaBuf bytes.Buffer
			enc := NewDeltaEncoder(&deltaBuf)
			errs, mismatched, _, err := BuildEpsilonHat(&hat, params, bytes.NewReader(bin), bytes.NewReader(scram), enc.Append)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := enc.Close(); err != nil {
				t.Fatal(err)
			}
			if len(errs) == 0 || mismatched == 0 {
				t.Fatalf("expected mismatch for non-zero leading bytes, got errs=%v mismatched=%d", errs, mismatched)
			}
			rebuilt := append([]byte{}, hat.Bytes()...)
			if err := ApplyDelta(sliceWriterAt(rebuilt), bytes.NewReader(deltaBuf.Bytes())); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(rebuilt, scram) {
				t.Fatalf("rebuilt scram does not match original for writeOffset=%d", wo)
			}
		})
	}
}

type sliceWriterAt []byte

func (s sliceWriterAt) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off+int64(len(p)) > int64(len(s)) {
		return 0, fmt.Errorf("out of bounds write at %d len %d", off, len(p))
	}
	copy(s[off:], p)
	return len(p), nil
}
