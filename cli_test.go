package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// TestCLIMissingPositional checks that each subcommand exits 1 when
// given zero or two positional arguments.
func TestCLIMissingPositional(t *testing.T) {
	for _, sub := range []string{"pack", "unpack", "verify", "inspect"} {
		t.Run(sub+"-zero", func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run([]string{sub}, io.Discard, &stderr); code != exitUsage {
				t.Fatalf("exit %d, want %d", code, exitUsage)
			}
		})
		t.Run(sub+"-two", func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run([]string{sub, "a", "b"}, io.Discard, &stderr); code != exitUsage {
				t.Fatalf("exit %d, want %d", code, exitUsage)
			}
		})
	}
}

// TestParseSubcommandInterleaved covers issue #11: flags after a
// positional argument were misclassified as positionals because Go's
// flag.Parse stops at the first non-flag token.
func TestParseSubcommandInterleaved(t *testing.T) {
	cases := []struct {
		name           string
		args           []string
		wantPositional []string
		wantOutput     string
		wantKeep       bool
	}{
		{"flags-after-positional",
			[]string{"file.cue", "-o", "out", "--keep-source"},
			[]string{"file.cue"}, "out", true},
		{"flags-before-positional",
			[]string{"-o", "out", "--keep-source", "file.cue"},
			[]string{"file.cue"}, "out", true},
		{"flags-around-positional",
			[]string{"-o", "out", "file.cue", "--keep-source"},
			[]string{"file.cue"}, "out", true},
		{"only-positional",
			[]string{"file.cue"},
			[]string{"file.cue"}, "", false},
		{"only-flags",
			[]string{"-o", "out", "--keep-source"},
			nil, "out", true},
		{"empty",
			[]string{},
			nil, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			var output string
			var keep bool
			pos, _, exit, ok := parseSubcommand("pack", "", tc.args, &stderr,
				func(fs *flag.FlagSet) {
					fs.StringVar(&output, "o", "", "")
					fs.BoolVar(&keep, "keep-source", false, "")
				})
			if !ok {
				t.Fatalf("parse failed (exit=%d): %s", exit, stderr.String())
			}
			if !reflect.DeepEqual(pos, tc.wantPositional) {
				t.Fatalf("positional = %v, want %v", pos, tc.wantPositional)
			}
			if output != tc.wantOutput {
				t.Fatalf("output = %q, want %q", output, tc.wantOutput)
			}
			if keep != tc.wantKeep {
				t.Fatalf("keep = %v, want %v", keep, tc.wantKeep)
			}
		})
	}
}

// TestCLIUnpackFlagsAfterPositional reproduces issue #11 end-to-end:
// `unpack <container> -o <out>` (positional first, flag after) must
// reconstruct the .scram, not bail with "expected exactly one
// positional argument".
func TestCLIUnpackFlagsAfterPositional(t *testing.T) {
	container := packSyntheticContainer(t)
	out := filepath.Join(filepath.Dir(container), "out.scram")
	var stderr bytes.Buffer
	if code := run([]string{"unpack", "-q", container, "-o", out}, io.Discard, &stderr); code != exitOK {
		t.Fatalf("unpack with flag after positional: exit %d; stderr=%s", code, stderr.String())
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("output not created: %v", err)
	}
}

// TestCLIUnknownFlag checks that each subcommand exits 1 on an unknown flag.
func TestCLIUnknownFlag(t *testing.T) {
	for _, sub := range []string{"pack", "unpack", "verify", "inspect"} {
		t.Run(sub, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run([]string{sub, "--no-such-flag"}, io.Discard, &stderr); code != exitUsage {
				t.Fatalf("%s --no-such-flag: exit %d, want %d", sub, code, exitUsage)
			}
		})
	}
}

// TestCLIHelp checks that --help exits 0 and prints the subcommand name.
func TestCLIHelp(t *testing.T) {
	checks := map[string]string{
		"pack": "miniscram pack", "unpack": "miniscram unpack",
		"verify": "USAGE:", "inspect": "miniscram inspect",
	}
	for sub, want := range checks {
		t.Run(sub, func(t *testing.T) {
			var stderr bytes.Buffer
			code := run([]string{sub, "--help"}, io.Discard, &stderr)
			if code != exitOK {
				t.Fatalf("exit %d; stderr=%s", code, stderr.String())
			}
			if !bytes.Contains(stderr.Bytes(), []byte(want)) {
				t.Fatalf("help missing %q:\n%s", want, stderr.String())
			}
		})
	}
}

// ─── success paths ────────────────────────────────────────────────────────────

// TestCLIPackHappyPath calls Pack() directly (CLI pack requires a full-disc
// fixture; flag parsing is covered by TestCLIMissingPositional/UnknownFlag).
func TestCLIPackHappyPath(t *testing.T) {
	dir := t.TempDir()
	disc := synthDisc(t, SynthOpts{MainSectors: 50, LeadoutSectors: 5})
	_, scramPath, cuePath := writeFixture(t, dir, disc)
	outPath := filepath.Join(dir, "x.miniscram")
	if err := Pack(PackOptions{
		CuePath: cuePath, ScramPath: scramPath, OutputPath: outPath,
		LeadinLBA: LBAPregapStart,
	}, NewReporter(io.Discard, true)); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("output not created: %v", err)
	}
}

func TestCLIVerifyAndUnpackHappyPath(t *testing.T) {
	container := packSyntheticContainer(t)
	var stderr bytes.Buffer
	if code := run([]string{"verify", container}, io.Discard, &stderr); code != exitOK {
		t.Fatalf("verify exit %d; stderr=%s", code, stderr.String())
	}
	outPath := filepath.Join(filepath.Dir(container), "out.scram")
	stderr.Reset()
	if code := run([]string{"unpack", "-q", "-o", outPath, container}, io.Discard, &stderr); code != exitOK {
		t.Fatalf("unpack exit %d; stderr=%s", code, stderr.String())
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("output not created: %v", err)
	}
}

// ─── failure paths ────────────────────────────────────────────────────────────

// TestCLIVerifyWrongBin: corrupt bin → exit 5.
func TestCLIVerifyWrongBin(t *testing.T) {
	dir := t.TempDir()
	disc := synthDisc(t, SynthOpts{MainSectors: 50, LeadoutSectors: 5})
	binPath, scramPath, cuePath := writeFixture(t, dir, disc)
	containerPath := filepath.Join(dir, "x.miniscram")
	if err := Pack(PackOptions{
		CuePath: cuePath, ScramPath: scramPath, OutputPath: containerPath,
		LeadinLBA: LBAPregapStart,
	}, NewReporter(io.Discard, true)); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	bin, _ := os.ReadFile(binPath)
	bin[100] ^= 0xFF
	os.WriteFile(binPath, bin, 0o644)
	var stderr bytes.Buffer
	if code := run([]string{"verify", "-q", containerPath}, io.Discard, &stderr); code != exitWrongBin {
		t.Fatalf("got %d want %d, stderr=%s", code, exitWrongBin, stderr.String())
	}
}

// TestCLIVerifyOutputHashMismatch: tamper recorded scram hash → exit 3.
func TestCLIVerifyOutputHashMismatch(t *testing.T) {
	containerPath, _, m := packForVerify(t)
	tamperContainerHash(t, containerPath, m.Scram.Hashes.SHA256)
	var stderr bytes.Buffer
	if code := run([]string{"verify", containerPath}, io.Discard, &stderr); code != exitVerifyFail {
		t.Fatalf("got %d want %d, stderr=%s", code, exitVerifyFail, stderr.String())
	}
}

// TestCLIInspectVersionMismatch: wrong version byte → exit 4 (exitIO).
func TestCLIInspectVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fake.miniscram")
	body := []byte("MSCM\xFF")
	os.WriteFile(path, body, 0o644)
	var stderr bytes.Buffer
	code := run([]string{"inspect", path}, io.Discard, &stderr)
	if code != exitIO {
		t.Fatalf("got %d want %d", code, exitIO)
	}
	if !bytes.Contains(stderr.Bytes(), []byte("container version")) {
		t.Fatalf("missing version-mismatch message: %s", stderr.String())
	}
}

// ─── misc ─────────────────────────────────────────────────────────────────────

func TestCLIUnknownCommand(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"foo"}, io.Discard, &stderr); code != exitUsage {
		t.Fatalf("got %d, want %d", code, exitUsage)
	}
	if !bytes.Contains(stderr.Bytes(), []byte("unknown command")) {
		t.Fatalf("missing 'unknown command': %s", stderr.String())
	}
}

func TestCLIVersion(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"--version"}, io.Discard, &stderr); code != exitOK {
		t.Fatalf("got %d", code)
	}
	if !bytes.Contains(stderr.Bytes(), []byte("miniscram")) {
		t.Fatalf("missing version: %s", stderr.String())
	}
}

func TestCLIVerifyProgressJSON(t *testing.T) {
	container := packSyntheticContainer(t)

	var stderr bytes.Buffer
	if code := run([]string{"verify", "--progress=json", container}, io.Discard, &stderr); code != exitOK {
		t.Fatalf("verify exit %d; stderr:\n%s", code, stderr.String())
	}

	// Parse stderr line-by-line as progressEvent. Skip blank lines.
	var events []progressEvent
	for _, line := range strings.Split(strings.TrimRight(stderr.String(), "\n"), "\n") {
		if line == "" {
			continue
		}
		var ev progressEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("non-JSON stderr line %q: %v\nfull stderr:\n%s", line, err, stderr.String())
		}
		events = append(events, ev)
	}

	// Each step must have a matching done; no fails on a happy-path run.
	openSteps := map[string]bool{}
	for _, ev := range events {
		switch ev.Type {
		case "step":
			openSteps[ev.Label] = true
		case "done":
			if !openSteps[ev.Label] {
				t.Errorf("done with no matching step: %q", ev.Label)
			}
			delete(openSteps, ev.Label)
		case "fail":
			t.Errorf("unexpected fail on happy path: %+v", ev)
		case "info", "warn":
			// fine; no assertions on contents
		default:
			t.Errorf("unknown event type %q in %+v", ev.Type, ev)
		}
	}
	if len(openSteps) != 0 {
		t.Errorf("steps opened but not closed: %v", openSteps)
	}

	// Sanity: verify emits these step substrings (substring because labels include paths).
	requiredSubstrings := []string{
		"verifying bin hashes",
		"applying delta",
		"verifying scram hashes",
	}
	for _, want := range requiredSubstrings {
		found := false
		for _, ev := range events {
			if ev.Type == "step" && strings.Contains(ev.Label, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing required step matching %q in event stream:\n%s", want, stderr.String())
		}
	}
}

func TestCLIProgressJSONQuietConflict(t *testing.T) {
	var stderr bytes.Buffer
	code := run([]string{"pack", "--progress=json", "--quiet", "/tmp/does-not-exist.cue"}, io.Discard, &stderr)
	if code != exitUsage {
		t.Errorf("exit = %d, want exitUsage (%d)", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "mutually exclusive") {
		t.Errorf("stderr missing 'mutually exclusive'; got:\n%s", stderr.String())
	}
}

func TestCLIPack_RemoveUnusedScramFlagDeletesFile(t *testing.T) {
	dir := t.TempDir()
	cue := "FILE \"x (Track 1).bin\" BINARY\n  TRACK 01 AUDIO\n    INDEX 01 00:00:00\n"
	cuePath := filepath.Join(dir, "x.cue")
	if err := os.WriteFile(cuePath, []byte(cue), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x (Track 1).bin"), make([]byte, SectorSize), 0o644); err != nil {
		t.Fatal(err)
	}
	scramPath := filepath.Join(dir, "x.scram")
	if err := os.WriteFile(scramPath, []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := runPack([]string{"--progress=json", "--remove-unused-scram", cuePath}, &stderr)
	if code == exitOK {
		t.Fatalf("exit = exitOK, want non-zero for ErrAudioOnlyDisc")
	}
	if _, err := os.Stat(scramPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("scram still exists (err=%v); want removed", err)
	}
}

func TestCLIPack_NoFlagKeepsFile(t *testing.T) {
	dir := t.TempDir()
	cue := "FILE \"x (Track 1).bin\" BINARY\n  TRACK 01 AUDIO\n    INDEX 01 00:00:00\n"
	cuePath := filepath.Join(dir, "x.cue")
	if err := os.WriteFile(cuePath, []byte(cue), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x (Track 1).bin"), make([]byte, SectorSize), 0o644); err != nil {
		t.Fatal(err)
	}
	scramPath := filepath.Join(dir, "x.scram")
	if err := os.WriteFile(scramPath, []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := runPack([]string{"--progress=json", cuePath}, &stderr)
	if code == exitOK {
		t.Fatalf("exit = exitOK, want non-zero")
	}
	if _, err := os.Stat(scramPath); err != nil {
		t.Errorf("scram missing (err=%v); want preserved without flag", err)
	}
}

// TestCLIPack_RemoveUnusedScram_ScramAlreadyGone confirms the flag
// is idempotent: a missing .scram is a no-op, not a warning. (Pack's
// stat-swallow already handles the "no UnusedScram event" side; this
// test pins the main.go Remove call's ENOENT swallow.)
func TestCLIPack_RemoveUnusedScram_ScramAlreadyGone(t *testing.T) {
	dir := t.TempDir()
	cue := "FILE \"x (Track 1).bin\" BINARY\n  TRACK 01 AUDIO\n    INDEX 01 00:00:00\n"
	cuePath := filepath.Join(dir, "x.cue")
	if err := os.WriteFile(cuePath, []byte(cue), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x (Track 1).bin"), make([]byte, SectorSize), 0o644); err != nil {
		t.Fatal(err)
	}
	// Intentionally do NOT create x.scram.
	var stderr bytes.Buffer
	code := runPack([]string{"--progress=json", "--remove-unused-scram", cuePath}, &stderr)
	if code == exitOK {
		t.Fatalf("exit = exitOK, want non-zero")
	}
	if strings.Contains(stderr.String(), "could not remove unused source") {
		t.Errorf("stderr contains warning about missing scram; should be silent: %q", stderr.String())
	}
}

func TestCLIUnpackVerifyWithBinFlag(t *testing.T) {
	disc := synthDisc(t, SynthOpts{MainSectors: 12, AudioTracks: 1, WriteOffset: 8})
	splitDir := t.TempDir()
	_, splitScram, splitCue := writeFixture(t, splitDir, disc)
	container := filepath.Join(splitDir, "x.miniscram")
	if err := Pack(PackOptions{
		CuePath: splitCue, ScramPath: splitScram, OutputPath: container,
		LeadinLBA: LBAPregapStart,
	}, nil); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	// A combined bin in a separate dir, named arbitrarily.
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "anything.bin")
	if err := os.WriteFile(binPath, combinedBinBytes(disc), 0o644); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	// verify --bin
	if code := run([]string{"verify", "--bin", binPath, container}, io.Discard, &stderr); code != exitOK {
		t.Fatalf("verify --bin exit %d (%s)", code, stderr.String())
	}
	// unpack --bin
	out := filepath.Join(t.TempDir(), "out.scram")
	stderr.Reset()
	if code := run([]string{"unpack", "-q", "--bin", binPath, "-o", out, container}, io.Discard, &stderr); code != exitOK {
		t.Fatalf("unpack --bin exit %d (%s)", code, stderr.String())
	}
	if got, want := mustHashFile(t, out), mustHashFile(t, splitScram); got != want {
		t.Fatalf("recovered scram %+v != original %+v", got, want)
	}
}

func TestCLIPackMissingScramPrintsError(t *testing.T) {
	dir := t.TempDir()
	cuePath := filepath.Join(dir, "disc.cue")
	cue := "FILE \"disc.bin\" BINARY\n  TRACK 01 MODE1/2352\n    INDEX 01 00:00:00\n"
	if err := os.WriteFile(cuePath, []byte(cue), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "disc.bin"), make([]byte, SectorSize), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := run([]string{"pack", cuePath}, io.Discard, &stderr)
	if code == exitOK {
		t.Fatal("expected non-zero exit for missing .scram")
	}
	if stderr.Len() == 0 {
		t.Fatal("expected error message on stderr, got empty")
	}
}

func TestCLIUnpackExistingOutputPrintsError(t *testing.T) {
	container := packSyntheticContainer(t)
	existing := filepath.Join(filepath.Dir(container), "already.scram")
	if err := os.WriteFile(existing, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := run([]string{"unpack", container, "-o", existing}, io.Discard, &stderr)
	if code == exitOK {
		t.Fatal("expected non-zero exit when output exists without -f")
	}
	if !strings.Contains(stderr.String(), "already exists") {
		t.Fatalf("expected 'already exists' on stderr, got %q", stderr.String())
	}
}

func TestSignalCleanupRemovesTrackedTemps(t *testing.T) {
	dir := t.TempDir()
	tracked := filepath.Join(dir, "tracked.tmp")
	untracked := filepath.Join(dir, "untracked.tmp")
	for _, p := range []string{tracked, untracked} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	trackTemp(tracked)
	trackTemp(untracked)
	untrackTemp(untracked)

	var gotCode int
	handleSignal(syscall.SIGTERM, func(code int) { gotCode = code })
	if gotCode != 143 {
		t.Errorf("SIGTERM exit code = %d, want 143", gotCode)
	}
	if _, err := os.Stat(tracked); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("tracked temp file still exists: err=%v", err)
	}
	if _, err := os.Stat(untracked); err != nil {
		t.Errorf("untracked temp file should remain: err=%v", err)
	}
	if got := trackedTempCount(); got != 0 {
		t.Errorf("trackedTempCount() = %d, want 0", got)
	}

	handleSignal(os.Interrupt, func(code int) { gotCode = code })
	if gotCode != 130 {
		t.Errorf("SIGINT exit code = %d, want 130", gotCode)
	}
}

func TestPackUnpackVerifyLeaveNoTrackedTemps(t *testing.T) {
	container := packSyntheticContainer(t)
	if got := trackedTempCount(); got != 0 {
		t.Fatalf("after Pack, trackedTempCount = %d, want 0", got)
	}
	if err := Verify(VerifyOptions{ContainerPath: container}, NewReporter(io.Discard, true)); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got := trackedTempCount(); got != 0 {
		t.Fatalf("after Verify, trackedTempCount = %d, want 0", got)
	}
	out := filepath.Join(filepath.Dir(container), "reconstructed.scram")
	if err := Unpack(UnpackOptions{ContainerPath: container, OutputPath: out, Verify: true}, NewReporter(io.Discard, true)); err != nil {
		t.Fatalf("Unpack: %v", err)
	}
	if got := trackedTempCount(); got != 0 {
		t.Fatalf("after Unpack, trackedTempCount = %d, want 0", got)
	}
}
