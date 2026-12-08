package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// ---- synthetic release package ----

func testClusterFiles() map[string][]byte {
	files := map[string][]byte{
		"LICENSE":                []byte("PolyForm Noncommercial License 1.0.0"),
		"NOTICE":                 []byte("notice"),
		"README.md":              []byte("# carplay-6wa"),
		"install.sh":             []byte("#!/bin/sh\n# carplay-6wa install\n"),
		"uninstall.sh":           []byte("#!/bin/sh\n# carplay-6wa uninstall\n"),
		"bin/librghook.so":       []byte("fake-hook"),
		"bin/hud6wa_probe":       []byte("fake-renderer"),
		"bin/mm-ipod-wrapper.sh": []byte("#!/bin/sh\n# carplay-6wa wrapper\nexec /opt/conn/bin/carplay/mm-ipod.real \"$@\"\n"),
	}
	var sizes bytes.Buffer
	for _, name := range []string{"librghook.so", "hud6wa_probe", "mm-ipod-wrapper.sh"} {
		fmt.Fprintf(&sizes, "%d %s\n", len(files["bin/"+name]), name)
	}
	files["bin/SIZES"] = sizes.Bytes()
	return files
}

func buildClusterZIP(t *testing.T, files, manifestFor map[string][]byte) []byte {
	t.Helper()
	if manifestFor == nil {
		manifestFor = files
	}
	names := make([]string, 0, len(manifestFor))
	for name := range manifestFor {
		names = append(names, name)
	}
	sort.Strings(names)
	var sums bytes.Buffer
	for _, name := range names {
		fmt.Fprintf(&sums, "%s  ./%s\n", digest(manifestFor[name]), name)
	}
	files["SHA256SUMS"] = sums.Bytes()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	all := make([]string, 0, len(files))
	for name := range files {
		all = append(all, name)
	}
	sort.Strings(all)
	for _, name := range all {
		writer, err := archive.Create(cluster6waPrefix + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func testClusterPackage(t *testing.T) *clusterPackage {
	t.Helper()
	pkg, err := parseClusterArchive(buildClusterZIP(t, testClusterFiles(), nil))
	if err != nil {
		t.Fatal(err)
	}
	clusterPkgMu.Lock()
	clusterPkg = pkg
	clusterPkgMu.Unlock()
	t.Cleanup(func() {
		clusterPkgMu.Lock()
		clusterPkg = nil
		clusterPkgMu.Unlock()
		clusterPreviewMu.Lock()
		clusterPreviews = map[string]clusterPreview{}
		clusterPreviewMu.Unlock()
	})
	return pkg
}

func useTestJournal(t *testing.T) {
	t.Helper()
	clusterJournalOverride = filepath.Join(t.TempDir(), "cluster6wa-journal.json")
	t.Cleanup(func() { clusterJournalOverride = "" })
}

// ---- fake head unit ----

type clusterHU struct {
	firmware      string
	launcher      []byte // mm-ipod content; nil = missing
	original      []byte // mm-ipod.real content; nil = missing
	managed       map[string][]byte
	managedDirSet bool
	cfg           string
	advanced      bool
	renderLog     string
	staged        map[string][]byte
	installMode   string // "", fail-nochange, fail-partial, interrupt
	uninstallFail bool
	offline       bool
	log           []string
}

func stockHU() *clusterHU {
	return &clusterHU{
		firmware: "NBTevo_Y24073J",
		launcher: append([]byte("\x7fELF stock mm-ipod"), make([]byte, 20000)...),
		cfg:      "[connectivity]\niap2_wifi /opt/conn/bin/carplay/mm-ipod\n",
		staged:   map[string][]byte{},
	}
}

func (h *clusterHU) run(cmd string, input []byte, _ int) ([]byte, error) {
	h.log = append(h.log, cmd)
	if h.offline {
		return nil, errors.New("connection lost")
	}
	switch {
	case cmd == "/bin/sh -s":
		script := string(input)
		if strings.Contains(script, "profile=done") {
			return []byte(h.profile()), nil
		}
		if strings.Contains(script, "--- end ---") {
			if h.renderLog == "" {
				return []byte("--- render ---\n--- rghook ---\n--- end ---\n"), nil
			}
			return []byte("--- render ---\n" + h.renderLog + "\n--- rghook ---\n--- end ---\n"), nil
		}
		if strings.Contains(script, "cluster6wa-recovery") {
			if h.launcher != nil || h.original == nil {
				return nil, errors.New("mv: cannot rename")
			}
			h.launcher, h.original = h.original, nil
			return []byte("cluster6wa-recovery=done\n"), nil
		}
		return nil, errors.New("unexpected stdin script")
	case strings.HasPrefix(cmd, "cat "):
		return h.read(strings.TrimPrefix(cmd, "cat "))
	case strings.HasPrefix(cmd, "umask 077; set -C; cat > "):
		h.staged[strings.TrimPrefix(cmd, "umask 077; set -C; cat > ")] = bytes.Clone(input)
		return nil, nil
	case strings.HasPrefix(cmd, "umask 077; mkdir "), strings.HasPrefix(cmd, "rm -f "):
		return nil, nil
	case strings.HasPrefix(cmd, "/bin/sh ") && strings.HasSuffix(cmd, "/install.sh"):
		return h.applyInstall()
	case strings.HasPrefix(cmd, "/bin/sh ") && strings.HasSuffix(cmd, "/uninstall.sh"):
		return h.applyUninstall()
	}
	return nil, nil
}

func (h *clusterHU) read(path string) ([]byte, error) {
	miss := func() ([]byte, error) {
		return nil, fmt.Errorf("cat: %s: No such file or directory", path)
	}
	switch path {
	case c6waMMIPod:
		if h.launcher == nil {
			return miss()
		}
		return bytes.Clone(h.launcher), nil
	case c6waOriginal:
		if h.original == nil {
			return miss()
		}
		return bytes.Clone(h.original), nil
	case c6waManagedDir + "/librghook.so":
		if data, ok := h.managed["librghook.so"]; ok {
			return bytes.Clone(data), nil
		}
		return miss()
	case c6waManagedDir + "/hud6wa_probe":
		if data, ok := h.managed["hud6wa_probe"]; ok {
			return bytes.Clone(data), nil
		}
		return miss()
	}
	if data, ok := h.staged[path]; ok {
		return bytes.Clone(data), nil
	}
	return miss()
}

func (h *clusterHU) stagedFile(suffix string) []byte {
	for name, data := range h.staged {
		if strings.HasSuffix(name, suffix) {
			return data
		}
	}
	return nil
}

func (h *clusterHU) applyInstall() ([]byte, error) {
	wrapper := h.stagedFile("/bin/mm-ipod-wrapper.sh")
	if wrapper == nil {
		return []byte("!! missing bin/mm-ipod-wrapper.sh next to install.sh"), errors.New("exit 1")
	}
	switch h.installMode {
	case "fail-nochange":
		return []byte("!! cannot remount /fs/sda0 read-write\n!! nothing was changed"), errors.New("exit 1")
	case "interrupt":
		h.original, h.launcher = h.launcher, nil
		return nil, errors.New("connection lost")
	case "fail-partial":
		h.original, h.launcher = h.launcher, wrapper
		h.managed = map[string][]byte{"librghook.so": []byte("corrupted"), "hud6wa_probe": h.stagedFile("/bin/hud6wa_probe")}
		h.managedDirSet = true
		return []byte("== installed"), nil
	}
	h.original, h.launcher = h.launcher, wrapper
	h.managed = map[string][]byte{
		"librghook.so": h.stagedFile("/bin/librghook.so"),
		"hud6wa_probe": h.stagedFile("/bin/hud6wa_probe"),
	}
	h.managedDirSet = true
	return []byte("== installed. Power-cycle the head unit"), nil
}

func (h *clusterHU) applyUninstall() ([]byte, error) {
	if h.uninstallFail {
		return []byte("!! cannot remount /fs/sda0 read-write"), errors.New("exit 1")
	}
	if h.launcher == nil || !bytes.Contains(h.launcher, []byte("carplay-6wa")) {
		return []byte("!! mm-ipod is not the carplay-6wa wrapper: nothing to undo here"), errors.New("exit 1")
	}
	if h.original == nil {
		return []byte("!! mm-ipod.real is missing: cannot restore"), errors.New("exit 1")
	}
	h.launcher, h.original = h.original, nil
	h.managed, h.managedDirSet = nil, false
	return []byte("== removed. Power-cycle the head unit"), nil
}

func (h *clusterHU) profile() string {
	var out bytes.Buffer
	switch {
	case h.launcher == nil:
		out.WriteString("launcher=missing\n")
	case bytes.Contains(h.launcher, []byte("carplay-6wa")):
		out.WriteString("launcher=wrapper6wa\n")
	case bytes.HasPrefix(h.launcher, []byte("#!")):
		out.WriteString("launcher=foreign\n")
	default:
		out.WriteString("launcher=binary\n")
	}
	if h.launcher != nil {
		fmt.Fprintf(&out, "launcher_size=%d\n", len(h.launcher))
	}
	if h.original != nil {
		out.WriteString("original=present\n")
		fmt.Fprintf(&out, "original_size=%d\n", len(h.original))
	} else {
		out.WriteString("original=missing\n")
	}
	if h.managedDirSet {
		out.WriteString("manageddir=present\n")
	} else {
		out.WriteString("manageddir=absent\n")
	}
	for _, entry := range []struct{ key, file string }{{"hook", "librghook.so"}, {"renderer", "hud6wa_probe"}} {
		if _, ok := h.managed[entry.file]; ok {
			out.WriteString(entry.key + "=present\n")
		} else {
			out.WriteString(entry.key + "=absent\n")
		}
	}
	if h.cfg != "" {
		out.WriteString("cfg=present\n")
		if strings.Contains(h.cfg, "rgi_hook") || strings.Contains(h.cfg, "librghook") || strings.Contains(h.cfg, "libnbt_carplay") {
			out.WriteString("cfg_preload=present\n")
		} else {
			out.WriteString("cfg_preload=absent\n")
		}
		if strings.Contains(h.cfg, "iap2_wifi") || strings.Contains(h.cfg, "iap2_Wifi") {
			out.WriteString("wireless=configured\n")
		} else {
			out.WriteString("wireless=absent\n")
		}
	} else {
		out.WriteString("cfg=missing\n")
	}
	if h.advanced {
		out.WriteString("advanced=present\n")
	} else {
		out.WriteString("advanced=absent\n")
	}
	fmt.Fprintf(&out, "firmware=%s\n", h.firmware)
	if h.renderLog != "" {
		out.WriteString("renderlog=present\n")
		for i, line := range strings.Split(strings.TrimSpace(h.renderLog), "\n") {
			if i >= 5 {
				break
			}
			out.WriteString("renderlog_line=" + line + "\n")
		}
	} else {
		out.WriteString("renderlog=absent\n")
	}
	out.WriteString("profile=done\n")
	return out.String()
}

func huProfile(t *testing.T, h *clusterHU) (map[string][]string, string) {
	t.Helper()
	fields, err := collectClusterProfile(h)
	if err != nil {
		t.Fatal(err)
	}
	return fields, clusterStateOf(fields)
}

// ---- archive validation ----

func TestClusterArchiveValidation(t *testing.T) {
	files := testClusterFiles()
	if _, err := parseClusterArchive(buildClusterZIP(t, files, nil)); err != nil {
		t.Fatalf("rejected the reviewed package: %v", err)
	}
	t.Run("altered payload", func(t *testing.T) {
		altered := testClusterFiles()
		altered["bin/hud6wa_probe"] = []byte("tampered renderer")
		if _, err := parseClusterArchive(buildClusterZIP(t, altered, files)); err == nil ||
			!strings.Contains(err.Error(), "manifest checksum") {
			t.Fatalf("accepted an altered payload: %v", err)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		incomplete := testClusterFiles()
		delete(incomplete, "bin/librghook.so")
		if _, err := parseClusterArchive(buildClusterZIP(t, incomplete, files)); err == nil {
			t.Fatal("accepted a package with a missing file")
		}
	})
	t.Run("unlisted file", func(t *testing.T) {
		extra := testClusterFiles()
		extra["extra.bin"] = []byte("surprise")
		if _, err := parseClusterArchive(buildClusterZIP(t, extra, files)); err == nil ||
			!strings.Contains(err.Error(), "not listed") {
			t.Fatalf("accepted an unlisted file: %v", err)
		}
	})
	t.Run("wrong sizes manifest", func(t *testing.T) {
		badSizes := testClusterFiles()
		badSizes["bin/SIZES"] = []byte("1 librghook.so\n1 hud6wa_probe\n1 mm-ipod-wrapper.sh\n")
		if _, err := parseClusterArchive(buildClusterZIP(t, badSizes, nil)); err == nil ||
			!strings.Contains(err.Error(), "recorded size") {
			t.Fatalf("accepted a wrong size manifest: %v", err)
		}
	})
	t.Run("unsafe path", func(t *testing.T) {
		var buffer bytes.Buffer
		archive := zip.NewWriter(&buffer)
		for name, content := range map[string][]byte{
			cluster6waPrefix + "install.sh": []byte("#!/bin/sh"),
			cluster6waPrefix + "../evil.sh": []byte("payload"),
		} {
			writer, _ := archive.Create(name)
			writer.Write(content)
		}
		archive.Close()
		if _, err := parseClusterArchive(buffer.Bytes()); err == nil ||
			!strings.Contains(err.Error(), "unsafe path") {
			t.Fatalf("accepted an unsafe path: %v", err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		var buffer bytes.Buffer
		archive := zip.NewWriter(&buffer)
		header := &zip.FileHeader{Name: cluster6waPrefix + "bin/evil"}
		header.SetMode(os.ModeSymlink | 0o777)
		writer, _ := archive.CreateHeader(header)
		writer.Write([]byte("/etc"))
		archive.Close()
		if _, err := parseClusterArchive(buffer.Bytes()); err == nil ||
			!strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("accepted a symlink: %v", err)
		}
	})
}

// The build embeds the exact reviewed release. The snapshot loads on first
// use and verifies its digest and archive manifests.
func TestClusterBuiltInRelease(t *testing.T) {
	if digest(cluster6waBuiltInZIP) != cluster6waZIPSHA256 {
		t.Fatalf("the built-in ZIP does not match the pinned digest: %s", digest(cluster6waBuiltInZIP))
	}
	t.Cleanup(func() {
		clusterPkgMu.Lock()
		clusterPkg = nil
		clusterPkgMu.Unlock()
	})
	pkg, err := ensureClusterPackage()
	if err != nil {
		t.Fatal(err)
	}
	if pkg.digest != cluster6waZIPSHA256 {
		t.Fatalf("snapshot digest = %s", pkg.digest)
	}
	for _, name := range clusterInstallFiles {
		if len(pkg.files[name]) == 0 {
			t.Fatalf("snapshot is missing %s", name)
		}
	}
	again, err := ensureClusterPackage()
	if err != nil || again != pkg {
		t.Fatalf("second load: %v %v", again, err)
	}
}

// ---- compatibility decisions ----

func TestClusterEvaluation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(h *clusterHU)
		confirm bool
		ops     []clusterOp
		status  string
		state   string
		action  string // expected in Actions; "" expects none
	}{
		{name: "supported stock", confirm: true, status: "available", state: "stock", action: "preview-install"},
		{name: "unconfirmed cluster", status: "unconfirmed", state: "stock"},
		{name: "unlisted firmware", mutate: func(h *clusterHU) { h.firmware = "NBTevo_S12345A" }, confirm: true, status: "unconfirmed", state: "stock"},
		{name: "missing firmware", mutate: func(h *clusterHU) { h.firmware = "" }, confirm: true, status: "unconfirmed", state: "stock"},
		{name: "no wireless instance", mutate: func(h *clusterHU) { h.cfg = "[connectivity]\nusb /opt/conn/bin/carplay/mm-ipod\n" }, confirm: true, status: "unconfirmed", state: "stock"},
		{name: "carplay advanced installed", mutate: func(h *clusterHU) { h.advanced = true }, confirm: true, status: "conflicting", state: "conflicting"},
		{name: "foreign wrapper", mutate: func(h *clusterHU) { h.launcher = []byte("#!/bin/sh\nexec /opt/conn/bin/carplay/mm-ipod.orig \"$@\"\n") }, confirm: true, status: "conflicting", state: "conflicting"},
		{name: "cfg preload", mutate: func(h *clusterHU) { h.cfg += "LD_PRELOAD=/opt/librghook.so\n" }, confirm: true, status: "conflicting", state: "conflicting"},
		{name: "no launcher", mutate: func(h *clusterHU) { h.launcher = nil }, confirm: true, status: "incompatible", state: "incompatible"},
		{
			name: "managed", confirm: true, status: "installed", state: "managed", action: "preview-remove",
			mutate: func(h *clusterHU) {
				h.launcher = []byte("#!/bin/sh\n# carplay-6wa wrapper\n")
				h.original = []byte("stock")
				h.managed = map[string][]byte{"librghook.so": []byte("hook"), "hud6wa_probe": []byte("renderer")}
				h.managedDirSet = true
			},
		},
		{
			name: "managed with unsupported cluster log", confirm: true, status: "installed", state: "managed", action: "preview-remove",
			mutate: func(h *clusterHU) {
				h.launcher = []byte("#!/bin/sh\n# carplay-6wa wrapper\n")
				h.original = []byte("stock")
				h.managed = map[string][]byte{"librghook.so": []byte("hook"), "hud6wa_probe": []byte("renderer")}
				h.managedDirSet = true
				h.renderLog = "HU software: NBTevo_Y24073J, DSI library 299684 B\nUNSUPPORTED CLUSTER\n"
			},
		},
		{
			name: "interrupted with evidence", confirm: true, status: "unconfirmed", state: "interrupted", action: "preview-recover",
			mutate: func(h *clusterHU) { h.launcher = nil; h.original = []byte("stock") },
			ops:    []clusterOp{{ID: "op-1", State: c6waRecoveryRequired, OriginalDigest: "abc"}},
		},
		{
			name: "interrupted without evidence", confirm: true, status: "unconfirmed", state: "interrupted",
			mutate: func(h *clusterHU) { h.launcher = nil; h.original = []byte("stock") },
		},
		{
			name: "contradictory leftovers", confirm: true, status: "unconfirmed", state: "unknown",
			mutate: func(h *clusterHU) {
				h.managed = map[string][]byte{"librghook.so": []byte("hook")}
				h.managedDirSet = true
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := stockHU()
			if tc.mutate != nil {
				tc.mutate(h)
			}
			fields, state := huProfile(t, h)
			if state != tc.state {
				t.Fatalf("state = %s, want %s", state, tc.state)
			}
			ev := evaluateCluster(state, fields, tc.confirm, tc.ops)
			if ev.Status != tc.status {
				t.Fatalf("status = %s (%v), want %s", ev.Status, ev.Reasons, tc.status)
			}
			if tc.action != "" {
				found := false
				for _, action := range ev.Actions {
					found = found || action == tc.action
				}
				if !found {
					t.Fatalf("actions %v do not include %s", ev.Actions, tc.action)
				}
			} else if len(ev.Actions) != 0 {
				t.Fatalf("unexpected actions %v", ev.Actions)
			}
		})
	}
}

func TestClusterLogsReadsRenderAndHookLogs(t *testing.T) {
	h := stockHU()
	h.renderLog = "HU software: NBTevo_Y24073J, DSI library 299684 B\n[probe] street SetText: 00 04 00 0E 01 0E 31"
	out := clusterLogsOutcome(h)
	if out.State != "checked" || !strings.Contains(out.Message, "0E 01") || !strings.Contains(out.Message, "--- rghook ---") {
		t.Fatalf("logs: %s", out.Message)
	}
	empty := clusterLogsOutcome(stockHU())
	if !strings.Contains(empty.Message, "No Cluster Navigation logs") {
		t.Fatalf("empty logs: %s", empty.Message)
	}
}

// ---- lifecycle transitions ----

func TestClusterInstallRemoveLifecycle(t *testing.T) {
	useTestJournal(t)
	pkg := testClusterPackage(t)
	h := stockHU()
	original := bytes.Clone(h.launcher)
	target := "10.0.0.7 fp"

	op, err := clusterInstall(h, target, pkg)
	if err != nil {
		t.Fatalf("install: %v (%s)", err, op.Message)
	}
	if op.State != c6waAwaitingRestart {
		t.Fatalf("install state = %s, want %s", op.State, c6waAwaitingRestart)
	}
	if op.OriginalDigest != digest(original) {
		t.Fatal("the recovery evidence does not record the original launcher")
	}
	if !bytes.Equal(h.launcher, pkg.files["bin/mm-ipod-wrapper.sh"]) || !bytes.Equal(h.original, original) {
		t.Fatal("the wrapper or the preserved original is wrong after install")
	}
	if !bytes.Equal(h.managed["librghook.so"], pkg.files["bin/librghook.so"]) {
		t.Fatal("the hook was not copied")
	}
	if _, state := huProfile(t, h); state != "managed" {
		t.Fatalf("state after install = %s", state)
	}
	if saved := loadClusterOps(); len(saved) != 1 || saved[0].State != c6waAwaitingRestart {
		t.Fatalf("journal = %+v", saved)
	}

	// Restart evidence promotes the pending operation during a check.
	h.renderLog = "HU software: NBTevo_Y24073J, DSI library 299684 B\n[most] registered"
	outcome := performCluster(request{Cluster: "check", ClusterConfirmed: true, Fingerprint: "fp"}, h, "10.0.0.7")
	if outcome.State != "checked" || !strings.Contains(outcome.Message, "INSTALLED") {
		t.Fatalf("check after restart: %s %s", outcome.State, outcome.Message)
	}
	if saved := loadClusterOps(); saved[0].State != c6waInstalled {
		t.Fatalf("journal after restart evidence = %s", saved[0].State)
	}

	ops := targetClusterOps(loadClusterOps(), target)
	remove, err := clusterRemove(h, target, pkg, ops)
	if err != nil {
		t.Fatalf("remove: %v (%s)", err, remove.Message)
	}
	if remove.State != c6waRemoved {
		t.Fatalf("remove state = %s (%s)", remove.State, remove.Message)
	}
	if !bytes.Equal(h.launcher, original) || h.original != nil || h.managed != nil {
		t.Fatal("the original state was not restored after removal")
	}
	if _, state := huProfile(t, h); state != "stock" {
		t.Fatalf("state after removal = %s", state)
	}
}

func TestClusterInstallFailures(t *testing.T) {
	t.Run("script fails without changes", func(t *testing.T) {
		useTestJournal(t)
		pkg := testClusterPackage(t)
		h := stockHU()
		h.installMode = "fail-nochange"
		original := bytes.Clone(h.launcher)
		op, err := clusterInstall(h, "target fp", pkg)
		if err == nil || op.State != c6waFailed {
			t.Fatalf("state = %s, error = %v", op.State, err)
		}
		if !bytes.Equal(h.launcher, original) || h.original != nil {
			t.Fatal("a failed install changed the target")
		}
	})
	t.Run("disconnect after the original was moved aside", func(t *testing.T) {
		useTestJournal(t)
		pkg := testClusterPackage(t)
		h := stockHU()
		h.installMode = "interrupt"
		original := bytes.Clone(h.launcher)
		target := "target fp"
		op, err := clusterInstall(h, target, pkg)
		if err == nil || op.State != c6waRecoveryRequired {
			t.Fatalf("state = %s, error = %v", op.State, err)
		}
		fields, state := huProfile(t, h)
		if state != "interrupted" {
			t.Fatalf("state = %s", state)
		}
		ev := evaluateCluster(state, fields, true, targetClusterOps(loadClusterOps(), target))
		if len(ev.Actions) != 1 || ev.Actions[0] != "preview-recover" {
			t.Fatalf("recovery was not offered: %v (%v)", ev.Actions, ev.Reasons)
		}
		recovered, err := clusterRecover(h, target, pkg, targetClusterOps(loadClusterOps(), target), state)
		if err != nil || recovered.State != c6waRecovered {
			t.Fatalf("recover state = %s, error = %v (%s)", recovered.State, err, recovered.Message)
		}
		if !bytes.Equal(h.launcher, original) || h.original != nil {
			t.Fatal("recovery did not restore the verified original")
		}
		if _, state := huProfile(t, h); state != "stock" {
			t.Fatalf("state after recovery = %s", state)
		}
	})
	t.Run("verification failure lands in recovery, never a silent retry", func(t *testing.T) {
		useTestJournal(t)
		pkg := testClusterPackage(t)
		h := stockHU()
		h.installMode = "fail-partial"
		target := "target fp"
		op, err := clusterInstall(h, target, pkg)
		if err == nil || op.State != c6waRecoveryRequired {
			t.Fatalf("state = %s, error = %v", op.State, err)
		}
		installRuns := 0
		for _, cmd := range h.log {
			if strings.HasPrefix(cmd, "/bin/sh ") && strings.HasSuffix(cmd, "/install.sh") {
				installRuns++
			}
		}
		if installRuns != 1 {
			t.Fatalf("install.sh ran %d times", installRuns)
		}
		// The managed state with a failed verification must not present as installed.
		fields, state := huProfile(t, h)
		ops := targetClusterOps(loadClusterOps(), target)
		ev := evaluateCluster(state, fields, true, ops)
		if !strings.Contains(strings.Join(ev.Reasons, " "), "uncertain") {
			t.Fatalf("the uncertain outcome was not reported: %v", ev.Reasons)
		}
		recovered, err := clusterRecover(h, target, pkg, ops, state)
		if err != nil || recovered.State != c6waRecovered {
			t.Fatalf("recover state = %s, error = %v (%s)", recovered.State, err, recovered.Message)
		}
		installRunsAfter := 0
		for _, cmd := range h.log {
			if strings.HasPrefix(cmd, "/bin/sh ") && strings.HasSuffix(cmd, "/install.sh") {
				installRunsAfter++
			}
		}
		if installRunsAfter != installRuns {
			t.Fatal("recovery re-ran the installer")
		}
		if _, state := huProfile(t, h); state != "stock" {
			t.Fatalf("state after recovery = %s", state)
		}
	})
	t.Run("removal refuses a mismatching preserved original", func(t *testing.T) {
		useTestJournal(t)
		pkg := testClusterPackage(t)
		h := stockHU()
		h.launcher = []byte("#!/bin/sh\n# carplay-6wa wrapper\n")
		h.original = []byte("something else entirely")
		h.managed = map[string][]byte{"librghook.so": []byte("hook"), "hud6wa_probe": []byte("renderer")}
		h.managedDirSet = true
		ops := []clusterOp{{ID: "op-1", State: c6waInstalled, OriginalDigest: digest([]byte("the real original"))}}
		op, err := clusterRemove(h, "target fp", pkg, ops)
		if err == nil || op.State != c6waFailed || !strings.Contains(op.Message, "manual investigation") {
			t.Fatalf("state = %s, error = %v, message = %s", op.State, err, op.Message)
		}
		if !bytes.Equal(h.launcher, []byte("#!/bin/sh\n# carplay-6wa wrapper\n")) {
			t.Fatal("a blocked removal changed the target")
		}
	})
	t.Run("disconnect during removal needs recovery", func(t *testing.T) {
		useTestJournal(t)
		pkg := testClusterPackage(t)
		h := stockHU()
		if _, err := clusterInstall(h, "target fp", pkg); err != nil {
			t.Fatal(err)
		}
		h.uninstallFail = true
		op, err := clusterRemove(h, "target fp", pkg, targetClusterOps(loadClusterOps(), "target fp"))
		if err == nil || op.State != c6waRecoveryRequired {
			t.Fatalf("state = %s, error = %v", op.State, err)
		}
	})
	t.Run("disconnect before any mutation changes nothing", func(t *testing.T) {
		useTestJournal(t)
		pkg := testClusterPackage(t)
		h := stockHU()
		original := bytes.Clone(h.launcher)
		h.offline = true
		if out := performCluster(request{Cluster: "check"}, h, "10.0.0.1"); out.State == "checked" ||
			!strings.Contains(out.Message, "could not read the CarPlay state") {
			t.Fatalf("a disconnected check reported %s: %s", out.State, out.Message)
		}
		op, err := clusterInstall(h, "target fp", pkg)
		if err == nil || op.State != c6waFailed || !strings.Contains(op.Message, "recovery evidence") {
			t.Fatalf("state = %s, error = %v, message = %s", op.State, err, op.Message)
		}
		if !bytes.Equal(h.launcher, original) || h.original != nil {
			t.Fatal("a disconnected install mutated the target")
		}
	})
}

func TestClusterBuiltInNeedsNoImport(t *testing.T) {
	useTestJournal(t)
	reset := func() {
		clusterPkgMu.Lock()
		clusterPkg = nil
		clusterPkgMu.Unlock()
		clusterPreviewMu.Lock()
		clusterPreviews = map[string]clusterPreview{}
		clusterPreviewMu.Unlock()
	}
	reset()
	t.Cleanup(reset)
	h := stockHU()
	out := performCluster(request{Cluster: "preview", ClusterOp: "install", ClusterConfirmed: true, Fingerprint: "fp"}, h, "10.1.1.1")
	if out.State != "preview" {
		t.Fatalf("preview without an import: %s", out.Message)
	}
	conf := performCluster(request{Cluster: "confirm", ClusterToken: out.Token, Fingerprint: "fp"}, h, "10.1.1.1")
	if conf.State != c6waAwaitingRestart {
		t.Fatalf("confirm: %s %s", conf.State, conf.Message)
	}
	if h.managed == nil || !bytes.Contains(h.launcher, []byte("carplay-6wa")) {
		t.Fatal("the built-in release did not install")
	}
}

// ---- preview binding ----

func TestClusterPreviewBinding(t *testing.T) {
	useTestJournal(t)
	pkg := testClusterPackage(t)
	const head = "10.0.0.9"
	preview := request{Cluster: "preview", ClusterOp: "install",
		ClusterConfirmed: true, Fingerprint: "SHA256:fp"}
	confirm := func(token string) request {
		return request{Cluster: "confirm", ClusterToken: token, Fingerprint: "SHA256:fp"}
	}

	result := performCluster(preview, stockHU(), head)
	if result.State != "preview" || result.Token == "" {
		t.Fatalf("preview: %s %s", result.State, result.Message)
	}
	for _, want := range []string{head, pkg.digest, "install", "power-cycle"} {
		if !strings.Contains(result.Message, want) {
			t.Fatalf("preview is missing %q:\n%s", want, result.Message)
		}
	}

	t.Run("stale preview", func(t *testing.T) {
		h := stockHU()
		first := performCluster(preview, h, head)
		h.advanced = true // a conflicting modification appeared
		second := performCluster(confirm(first.Token), h, head)
		if second.State == c6waAwaitingRestart || !strings.Contains(second.Message, "changed since the preview") {
			t.Fatalf("stale preview was executed: %s %s", second.State, second.Message)
		}
		if h.original != nil {
			t.Fatal("a stale confirmation mutated the target")
		}
	})
	t.Run("changed target", func(t *testing.T) {
		h := stockHU()
		first := performCluster(preview, h, head)
		other := confirm(first.Token)
		other.Fingerprint = "SHA256:different"
		second := performCluster(other, h, head)
		if !strings.Contains(second.Message, "different head unit") {
			t.Fatalf("changed target was accepted: %s", second.Message)
		}
	})
	t.Run("repeated confirmation", func(t *testing.T) {
		h := stockHU()
		first := performCluster(preview, h, head)
		second := performCluster(confirm(first.Token), h, head)
		if second.State != c6waAwaitingRestart {
			t.Fatalf("confirm: %s %s", second.State, second.Message)
		}
		third := performCluster(confirm(first.Token), h, head)
		if third.State == c6waAwaitingRestart || !strings.Contains(third.Message, "no longer bound") {
			t.Fatalf("a used token was accepted again: %s %s", third.State, third.Message)
		}
	})
	t.Run("blocked states cannot reach execution", func(t *testing.T) {
		for _, mutate := range []func(*clusterHU){
			func(h *clusterHU) { h.advanced = true },
			func(h *clusterHU) { h.launcher = []byte("#!/bin/sh\nexec mm-ipod.orig\n") },
			func(h *clusterHU) { h.firmware = "" },
		} {
			h := stockHU()
			mutate(h)
			launcherAfterMutate := bytes.Clone(h.launcher)
			result := performCluster(preview, h, head)
			if result.State == "preview" {
				t.Fatalf("a blocked target received a preview: %s", result.Message)
			}
			if h.original != nil || !bytes.Equal(h.launcher, launcherAfterMutate) {
				t.Fatal("a blocked preview mutated the target")
			}
		}
		unconfirmed := performCluster(request{Cluster: "preview", ClusterOp: "install",
			Fingerprint: "SHA256:fp"}, stockHU(), head)
		if unconfirmed.State == "preview" || !strings.Contains(unconfirmed.Message, "unconfirmed") {
			t.Fatalf("an unconfirmed cluster received a preview: %s", unconfirmed.Message)
		}
	})
}

// ---- regressions ----

func TestCarPlayFlagStillRejected(t *testing.T) {
	result := perform(request{CarPlay: true, Apps: []string{"BoostDeck"}})
	if !strings.Contains(result.Message, "ID6Apps menus") {
		t.Fatalf("CarPlay Advanced behavior changed: %s", result.Message)
	}
}

func TestClusterRejectsEntryNav(t *testing.T) {
	result := performClusterRequest(request{Cluster: "check", EntryNav: true, Head: "10.0.0.1", EntryPassword: "x"})
	if !strings.Contains(result.Message, "NBT Evo") {
		t.Fatalf("EntryNav2 was not rejected: %s", result.Message)
	}
}
