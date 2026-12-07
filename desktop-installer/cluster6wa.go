package main

// CarPlay Navigation → 6WA Cluster (project Nightline).
//
// One additional option in this installer: import the reviewed Cluster
// Navigation release (carplay-6wa) from a local ZIP, evaluate a read-only
// profile of the head unit, and install, remove or recover the package
// through its own reviewed scripts. The release is pinned by ZIP SHA-256 and
// is never bundled in the installer binary (PolyForm Noncommercial license:
// local import only). Every confirmation is bound to the target identity,
// the package digest and the observed state; any change invalidates it.

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// The reviewed Cluster Navigation release. The personal Nightline build ships
// this exact ZIP (non-commercial use under PolyForm; the archive retains the
// upstream LICENSE and NOTICE). Import of the same digest remains available
// for machines without the build asset.
const cluster6waZIPSHA256 = "ba750b9cc2a5c7fbb3309d50bb6e6f397f61f7d9ed6d36273733df8bff4a3ed9"

//go:embed cluster6wa/release.zip
var cluster6waBuiltInZIP []byte

const cluster6waPrefix = "bmw-carplay-cluster-navigation-main/"
const cluster6waMaxImport = 2 << 20
const cluster6waMaxFile = 1 << 20
const cluster6waMaxRead = 8 << 20
const cluster6waStageRoot = "/fs/sda1/opt"

// Head-unit paths, matching the reviewed package scripts.
const (
	c6waMMIPod     = "/fs/sda0/opt/conn/bin/carplay/mm-ipod"
	c6waOriginal   = "/fs/sda0/opt/conn/bin/carplay/mm-ipod.real"
	c6waManagedDir = "/fs/sda0/opt/carplay-6wa"
	c6waVersion    = "/opt/sys/etc/nbt_version.txt"
	c6waRenderLog  = "/tmp/carplay6wa.render.log"
)

// Firmware evidence. Only combinations with a recorded result are supported;
// anything else stays unconfirmed until evidence exists. Never infer the
// cluster type from these values.
var cluster6waSupportedFirmware = map[string]string{
	"NBTevo_Y24073J": "tested combination reported by the package README (BMW F22, 6WA cluster, wireless Google Maps, Nov 2026)",
}

var cluster6waRejectedFirmware = map[string]string{}

// Files staged to the head unit for each operation.
var clusterInstallFiles = []string{
	"install.sh", "uninstall.sh", "bin/SIZES",
	"bin/librghook.so", "bin/hud6wa_probe", "bin/mm-ipod-wrapper.sh",
}

var clusterRemoveFiles = []string{"uninstall.sh"}

// Operation states. Install: planned → backup_recorded → applying →
// verifying → awaiting_restart → installed. Remove: … → removed. Uncertain
// outcomes land in recovery_required; pre-mutation failures land in failed.
const (
	c6waPlanned          = "planned"
	c6waBackupRecorded   = "backup_recorded"
	c6waApplying         = "applying"
	c6waVerifying        = "verifying"
	c6waAwaitingRestart  = "awaiting_restart"
	c6waInstalled        = "installed"
	c6waRemoved          = "removed"
	c6waRecovered        = "recovered"
	c6waFailed           = "failed"
	c6waRecoveryRequired = "recovery_required"
)

const (
	c6waNextPreview = "present a fresh preview before starting again"
	c6waNextRecover = "recheck this target, then offer recovery"
	c6waNextManual  = "preserve the evidence; manual recovery required"
	c6waNextRestart = "power-cycle the head unit while parked, then check the status again"
	c6waNextNone    = ""
)

// clusterPackage is a verified in-memory snapshot of the imported release.
type clusterPackage struct {
	digest string
	name   string
	size   int64
	files  map[string][]byte
}

var (
	clusterPkgMu sync.Mutex
	clusterPkg   *clusterPackage
)

// importClusterPackage verifies the pinned digest and the archive contents,
// then keeps a stable snapshot for preview and execution.
func importClusterPackage(data []byte) (*clusterPackage, error) {
	if len(data) > cluster6waMaxImport {
		return nil, errors.New("the release ZIP exceeds the 2 MiB import limit")
	}
	if digest(data) != cluster6waZIPSHA256 {
		return nil, fmt.Errorf("this ZIP does not match the pinned Cluster Navigation release.\nExpected SHA-256: %s\nObserved SHA-256: %s", cluster6waZIPSHA256, digest(data))
	}
	pkg, err := parseClusterArchive(data)
	if err != nil {
		return nil, err
	}
	clusterPkgMu.Lock()
	clusterPkg = pkg
	clusterPkgMu.Unlock()
	return pkg, nil
}

func importedClusterPackage(digest string) (*clusterPackage, error) {
	clusterPkgMu.Lock()
	defer clusterPkgMu.Unlock()
	if clusterPkg == nil || clusterPkg.digest != digest {
		return nil, errors.New("the installer holds no snapshot of that release. Import the Cluster Navigation ZIP again.")
	}
	return clusterPkg, nil
}

// ensureClusterPackage returns the active snapshot: the freshly imported ZIP
// when the UI named one, otherwise the built-in reviewed release (loaded and
// verified on first use).
func ensureClusterPackage(want string) (*clusterPackage, error) {
	if want != "" {
		return importedClusterPackage(want)
	}
	clusterPkgMu.Lock()
	defer clusterPkgMu.Unlock()
	if clusterPkg == nil {
		if digest(cluster6waBuiltInZIP) != cluster6waZIPSHA256 {
			return nil, errors.New("the built-in Cluster Navigation release does not match the pinned digest")
		}
		pkg, err := parseClusterArchive(cluster6waBuiltInZIP)
		if err != nil {
			return nil, fmt.Errorf("the built-in Cluster Navigation release failed verification: %w", err)
		}
		clusterPkg = pkg
	}
	return clusterPkg, nil
}

var cluster6waRequired = []string{
	"SHA256SUMS", "LICENSE", "NOTICE", "README.md", "install.sh", "uninstall.sh",
	"bin/SIZES", "bin/librghook.so", "bin/hud6wa_probe", "bin/mm-ipod-wrapper.sh",
}

// parseClusterArchive reads the release ZIP, rejecting unsafe paths,
// symlinks, missing files, and altered manifests or payloads.
func parseClusterArchive(data []byte) (*clusterPackage, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("the release is not a readable ZIP archive: %w", err)
	}
	files := map[string][]byte{}
	for _, entry := range archive.File {
		if !strings.HasPrefix(entry.Name, cluster6waPrefix) {
			return nil, fmt.Errorf("unexpected archive layout: %s", entry.Name)
		}
		relative := strings.TrimPrefix(entry.Name, cluster6waPrefix)
		if relative == "" {
			continue // the single top-level folder
		}
		if strings.Contains(relative, "..") || strings.Contains(relative, "\\") || path.IsAbs(relative) {
			return nil, fmt.Errorf("unsafe path in the release archive: %s", entry.Name)
		}
		if entry.Mode().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() {
			return nil, fmt.Errorf("release entry %s is not a regular file", relative)
		}
		if entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > cluster6waMaxFile {
			return nil, fmt.Errorf("release entry %s has an unexpected size", relative)
		}
		reader, err := entry.Open()
		if err != nil {
			return nil, err
		}
		content, err := io.ReadAll(io.LimitReader(reader, cluster6waMaxFile+1))
		reader.Close()
		if err != nil || uint64(len(content)) != entry.UncompressedSize64 {
			return nil, fmt.Errorf("could not verify release entry %s", relative)
		}
		if _, duplicate := files[relative]; duplicate {
			return nil, fmt.Errorf("release entry %s appears twice", relative)
		}
		files[relative] = content
	}
	for _, name := range cluster6waRequired {
		if _, ok := files[name]; !ok {
			return nil, fmt.Errorf("required release file %s is missing", name)
		}
	}
	manifest, err := parseClusterManifest(files["SHA256SUMS"])
	if err != nil {
		return nil, err
	}
	for name, content := range files {
		if name == "SHA256SUMS" {
			continue
		}
		want, listed := manifest[name]
		if !listed {
			return nil, fmt.Errorf("release file %s is not listed in SHA256SUMS", name)
		}
		if digest(content) != want {
			return nil, fmt.Errorf("release file %s does not match its manifest checksum", name)
		}
		delete(manifest, name)
	}
	for name := range manifest {
		return nil, fmt.Errorf("release file %s is listed in SHA256SUMS but missing", name)
	}
	// The package's own size manifest must agree with the payload bytes.
	for _, line := range strings.Split(strings.TrimSpace(string(files["bin/SIZES"])), "\n") {
		size, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		content, present := files["bin/"+strings.TrimSpace(name)]
		if !present || fmt.Sprint(len(content)) != strings.TrimSpace(size) {
			return nil, fmt.Errorf("release file bin/%s does not match its recorded size", strings.TrimSpace(name))
		}
	}
	return &clusterPackage{digest: digest(data), name: strings.TrimSuffix(cluster6waPrefix, "/"), size: int64(len(data)), files: files}, nil
}

func parseClusterManifest(data []byte) (map[string]string, error) {
	manifest := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sum, name, ok := strings.Cut(line, " ")
		if !ok {
			return nil, fmt.Errorf("unreadable manifest line %q", line)
		}
		name = strings.TrimSpace(name)
		name = strings.TrimPrefix(name, "*")
		name = strings.TrimPrefix(name, "./")
		sum = strings.TrimSpace(sum)
		if _, err := hex.DecodeString(sum); err != nil || len(sum) != 64 {
			return nil, fmt.Errorf("manifest line %q does not contain a SHA-256 sum", line)
		}
		manifest[name] = strings.ToLower(sum)
	}
	if len(manifest) == 0 {
		return nil, errors.New("the release manifest is empty")
	}
	return manifest, nil
}

// clusterField is one read-only observation with its collection state.
type clusterField struct {
	Name, Value, State, Reason string
}

// The profile script uses only utilities the reviewed package itself relies
// on (test, grep, wc, cat, sed). It always exits zero so partial evidence is
// still reported.
const clusterProfileScript = `mmi=/fs/sda0/opt/conn/bin/carplay/mm-ipod
real=/fs/sda0/opt/conn/bin/carplay/mm-ipod.real
mgd=/fs/sda0/opt/carplay-6wa
cfg=/fs/sda0/opt/conn/bin/Connectivity.cfg
adv=/var/opt/hmi/data/rw/Plugins/CarPlayMenu
size() { set -- $(wc -c < "$1" 2>/dev/null); echo "${1:-0}"; }
if test -L "$mmi"; then echo launcher=symlink
elif test ! -e "$mmi"; then echo launcher=missing
elif grep carplay-6wa "$mmi" >/dev/null 2>&1; then echo launcher=wrapper6wa
elif grep '^#!' "$mmi" >/dev/null 2>&1; then echo launcher=foreign
else echo launcher=binary; fi
if test -e "$mmi" && test ! -L "$mmi"; then echo "launcher_size=$(size "$mmi")"; fi
if test -L "$real"; then echo original=symlink
elif test ! -e "$real"; then echo original=missing
else echo original=present; echo "original_size=$(size "$real")"; fi
if test -d "$mgd" && test ! -L "$mgd"; then echo manageddir=present; else echo manageddir=absent; fi
if test -f "$mgd/librghook.so"; then echo hook=present; else echo hook=absent; fi
if test -f "$mgd/hud6wa_probe"; then echo renderer=present; else echo renderer=absent; fi
if test -f "$cfg" && test ! -L "$cfg"; then
echo cfg=present
if grep rgi_hook "$cfg" >/dev/null 2>&1 || grep librghook "$cfg" >/dev/null 2>&1 || grep libnbt_carplay "$cfg" >/dev/null 2>&1; then echo cfg_preload=present; else echo cfg_preload=absent; fi
if grep iap2_wifi "$cfg" >/dev/null 2>&1 || grep iap2_Wifi "$cfg" >/dev/null 2>&1; then echo wireless=configured; else echo wireless=absent; fi
else echo cfg=missing; fi
if test -e "$adv" || test -L "$adv"; then echo advanced=present; else echo advanced=absent; fi
echo "firmware=$(cat /opt/sys/etc/nbt_version.txt 2>/dev/null)"
if test -f /tmp/carplay6wa.render.log; then
echo renderlog=present
sed -n '1,5p' /tmp/carplay6wa.render.log | while read line; do echo "renderlog_line=$line"; done
else echo renderlog=absent; fi
echo profile=done
`

func collectClusterProfile(r remoteRunner) (map[string][]string, error) {
	out, err := r.run("/bin/sh -s", []byte(clusterProfileScript), 16384)
	if err != nil {
		return nil, err
	}
	fields := map[string][]string{}
	for _, line := range strings.Split(string(out), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) == "" {
			continue
		}
		fields[strings.TrimSpace(key)] = append(fields[strings.TrimSpace(key)], value)
	}
	if len(fields["profile"]) == 0 || fields["profile"][0] != "done" {
		return nil, errors.New("the head unit returned an incomplete CarPlay profile")
	}
	return fields, nil
}

func clusterFieldValue(f map[string][]string, key string) string {
	if values := f[key]; len(values) > 0 {
		return strings.TrimSpace(values[0])
	}
	return ""
}

// clusterStateOf classifies the package state: stock, managed, conflicting,
// interrupted (original moved aside, launcher missing), damaged (incomplete
// managed install), incompatible (no CarPlay launcher) or unknown.
func clusterStateOf(f map[string][]string) string {
	launcher := clusterFieldValue(f, "launcher")
	original := clusterFieldValue(f, "original")
	switch {
	case launcher == "symlink" || launcher == "foreign" ||
		clusterFieldValue(f, "cfg_preload") == "present" ||
		clusterFieldValue(f, "advanced") == "present":
		return "conflicting"
	case launcher == "wrapper6wa":
		if original == "present" && clusterFieldValue(f, "manageddir") == "present" &&
			clusterFieldValue(f, "hook") == "present" && clusterFieldValue(f, "renderer") == "present" {
			return "managed"
		}
		return "damaged"
	case launcher == "binary":
		if original == "present" || original == "symlink" || clusterFieldValue(f, "manageddir") == "present" ||
			clusterFieldValue(f, "hook") == "present" || clusterFieldValue(f, "renderer") == "present" {
			return "unknown"
		}
		return "stock"
	case launcher == "missing":
		if original == "present" {
			return "interrupted"
		}
		if clusterFieldValue(f, "manageddir") == "present" || clusterFieldValue(f, "hook") == "present" ||
			clusterFieldValue(f, "renderer") == "present" || original == "symlink" {
			return "unknown"
		}
		return "incompatible"
	}
	return "unknown"
}

// clusterStateHash binds a preview to the observed state. Runtime evidence
// (renderer logs) is excluded so it cannot invalidate an otherwise identical
// target between preview and confirmation.
var clusterHashFields = []string{
	"advanced", "cfg", "cfg_preload", "firmware", "hook", "launcher",
	"launcher_size", "manageddir", "original", "original_size", "renderer", "wireless",
}

func clusterStateHash(f map[string][]string) string {
	var buffer bytes.Buffer
	for _, key := range clusterHashFields {
		fmt.Fprintf(&buffer, "%s=%s\n", key, clusterFieldValue(f, key))
	}
	return digest(buffer.Bytes())
}

// clusterEval is the deterministic evaluation of one profile snapshot.
type clusterEval struct {
	Status   string // available, installed, incompatible, unconfirmed, conflicting
	Reasons  []string
	Evidence []clusterField
	Actions  []string // preview-install, preview-remove, preview-recover
}

func evaluateCluster(state string, f map[string][]string, confirmed bool, ops []clusterOp) clusterEval {
	ev := clusterEval{Evidence: clusterEvidence(f, confirmed)}
	firmware := firmwareName(clusterFieldValue(f, "firmware"))
	recoverable := state == "interrupted" || state == "damaged"

	switch state {
	case "managed":
		ev.Status = "installed"
		ev.Reasons = append(ev.Reasons, "Cluster Navigation (carplay-6wa) is installed and managed by this installer.")
		if op := latestClusterOp(ops); op != nil && op.State == c6waRecoveryRequired {
			ev.Reasons = append(ev.Reasons, "The last operation ended uncertain: "+op.Message+" An uncertain change is never retried automatically; verify or remove the installation.")
			ev.Actions = []string{"preview-remove", "preview-recover"}
			return ev
		}
		if latestClusterOp(ops) != nil && latestClusterOp(ops).State == c6waAwaitingRestart {
			ev.Reasons = append(ev.Reasons, "Restart pending: power-cycle the head unit while parked to load the wrapper.")
		}
		for _, line := range f["renderlog_line"] {
			if strings.Contains(line, "UNSUPPORTED CLUSTER") {
				ev.Reasons = append(ev.Reasons, "The renderer reports UNSUPPORTED CLUSTER: this cluster is not a 6WA. Remove the package.")
			}
		}
		ev.Actions = []string{"preview-remove"}
		return ev
	case "conflicting":
		ev.Status = "conflicting"
		switch {
		case clusterFieldValue(f, "launcher") == "foreign":
			ev.Reasons = append(ev.Reasons, "mm-ipod is already replaced by another CarPlay modification's wrapper. Uninstall that modification first.")
		case clusterFieldValue(f, "launcher") == "symlink":
			ev.Reasons = append(ev.Reasons, "mm-ipod is a symbolic link; the CarPlay launcher state cannot be trusted.")
		}
		if clusterFieldValue(f, "cfg_preload") == "present" {
			ev.Reasons = append(ev.Reasons, "Connectivity.cfg already preloads a CarPlay hook into mm-ipod. Restore the stock Connectivity.cfg first.")
		}
		if clusterFieldValue(f, "advanced") == "present" {
			ev.Reasons = append(ev.Reasons, "A CarPlay Advanced installation was found. Coexistence with the 6WA package has not been verified, so both actions are blocked.")
		}
		if clusterFieldValue(f, "launcher") == "wrapper6wa" && clusterFieldValue(f, "original") == "present" &&
			clusterFieldValue(f, "manageddir") == "present" {
			ev.Reasons = append(ev.Reasons, "The managed 6WA package is itself installed; removing it is permitted to resolve the conflict.")
			ev.Actions = []string{"preview-remove"}
		}
		return ev
	case "incompatible":
		ev.Status = "incompatible"
		ev.Reasons = append(ev.Reasons, "No CarPlay launcher (mm-ipod) was found: this is not an NBT Evo head unit with CarPlay.")
		return ev
	case "interrupted":
		ev.Status = "unconfirmed"
		ev.Reasons = append(ev.Reasons, "A previous operation was interrupted after the original mm-ipod was moved aside. The upstream uninstaller cannot restore this state.")
	case "damaged":
		ev.Status = "unconfirmed"
		ev.Reasons = append(ev.Reasons, "The managed installation is incomplete (wrapper, preserved original, hook and renderer must all be present).")
	case "unknown":
		ev.Status = "unconfirmed"
		ev.Reasons = append(ev.Reasons, "The CarPlay state is contradictory or could not be established. No write is bound to an unverified state; the recovery evidence is preserved.")
	case "stock":
		ev.Status = "available"
		if note, rejected := cluster6waRejectedFirmware[firmware]; rejected {
			ev.Status = "incompatible"
			ev.Reasons = append(ev.Reasons, fmt.Sprintf("Firmware %s is not supported: %s.", firmware, note))
		} else if note, supported := cluster6waSupportedFirmware[firmware]; supported {
			ev.Reasons = append(ev.Reasons, fmt.Sprintf("Firmware %s: %s.", firmware, note))
		} else if firmware == "" {
			ev.Status = "unconfirmed"
			ev.Reasons = append(ev.Reasons, "The firmware version could not be read, so the profile cannot be checked.")
		} else {
			ev.Status = "unconfirmed"
			ev.Reasons = append(ev.Reasons, fmt.Sprintf("Firmware %s has no recorded evidence yet; installation stays blocked until a result is documented.", firmware))
		}
		switch clusterFieldValue(f, "wireless") {
		case "configured":
			ev.Reasons = append(ev.Reasons, "Wireless CarPlay: Connectivity.cfg configures a wireless CarPlay instance.")
		case "absent":
			ev.Status = worseClusterStatus(ev.Status, "unconfirmed")
			ev.Reasons = append(ev.Reasons, "Wireless CarPlay availability is unconfirmed: Connectivity.cfg configures no wireless CarPlay instance.")
		default:
			ev.Status = worseClusterStatus(ev.Status, "unconfirmed")
			ev.Reasons = append(ev.Reasons, "Wireless CarPlay availability is unknown: Connectivity.cfg was not found.")
		}
		if !confirmed {
			ev.Status = worseClusterStatus(ev.Status, "unconfirmed")
			ev.Reasons = append(ev.Reasons, "The 6WA cluster type is unconfirmed. It cannot be established from the head unit; confirm it independently (window sticker, dealer, or the iDrive instrument-cluster menu), then check again.")
		}
		if ev.Status == "available" {
			ev.Actions = []string{"preview-install"}
		}
		return ev
	}
	if recoverable {
		if _, ok := clusterRecoveryDigest(ops); ok {
			ev.Reasons = append(ev.Reasons, "Recovery is available: a previous iDriveDeck operation recorded the digest of the original mm-ipod.")
			ev.Actions = []string{"preview-recover"}
		} else {
			ev.Reasons = append(ev.Reasons, "Recovery requires the digest recorded by a previous iDriveDeck operation on this machine. "+clusterManualRecovery)
		}
	}
	return ev
}

const clusterManualRecovery = "Manual recovery over SSH: mount -uw /fs/sda0; mv /fs/sda0/opt/conn/bin/carplay/mm-ipod.real /fs/sda0/opt/conn/bin/carplay/mm-ipod; chmod 755 /fs/sda0/opt/conn/bin/carplay/mm-ipod; mount -ur /fs/sda0"

// worseClusterStatus keeps the most blocking status:
// conflicting > incompatible > unconfirmed > installed/available.
func worseClusterStatus(a, b string) string {
	rank := map[string]int{"available": 0, "installed": 0, "unconfirmed": 1, "incompatible": 2, "conflicting": 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func clusterEvidence(f map[string][]string, confirmed bool) []clusterField {
	field := func(name, value, state, reason string) clusterField {
		return clusterField{Name: name, Value: value, State: state, Reason: reason}
	}
	observed := func(name, value string) clusterField {
		if value == "" {
			return field(name, "", "missing", "not observed on the head unit")
		}
		return field(name, value, "observed", "")
	}
	firmware := firmwareName(clusterFieldValue(f, "firmware"))
	evidence := []clusterField{
		observed("firmware", firmware),
		observed("launcher", clusterFieldValue(f, "launcher")),
		observed("launcher_size", clusterFieldValue(f, "launcher_size")),
		observed("preserved_original", clusterFieldValue(f, "original")),
		observed("managed_dir", clusterFieldValue(f, "manageddir")),
		observed("hook", clusterFieldValue(f, "hook")),
		observed("renderer", clusterFieldValue(f, "renderer")),
		observed("connectivity_cfg", clusterFieldValue(f, "cfg")),
		observed("cfg_preload", clusterFieldValue(f, "cfg_preload")),
		observed("wireless_carplay", clusterFieldValue(f, "wireless")),
		observed("carplay_advanced", clusterFieldValue(f, "advanced")),
	}
	if confirmed {
		evidence = append(evidence, field("cluster", "6WA (operator-confirmed)", "observed", "confirmed independently of the head unit"))
	} else {
		evidence = append(evidence, field("cluster", "", "missing",
			"cluster type cannot be established from the head-unit filesystem and is never inferred from firmware or library size"))
	}
	return evidence
}

// ---- preview binding ----

type clusterPreview struct {
	action      string // install, remove, recover
	pkgDigest   string
	head        string
	fingerprint string
	stateHash   string
	createdAt   time.Time
}

var (
	clusterPreviewMu sync.Mutex
	clusterPreviews  = map[string]clusterPreview{}
)

func storeClusterPreview(pv clusterPreview) string {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return ""
	}
	id := hex.EncodeToString(token[:])
	pv.createdAt = time.Now()
	clusterPreviewMu.Lock()
	defer clusterPreviewMu.Unlock()
	for key, stored := range clusterPreviews {
		if time.Since(stored.createdAt) > 30*time.Minute {
			delete(clusterPreviews, key)
		}
	}
	clusterPreviews[id] = pv
	return id
}

// takeClusterPreview removes and returns the preview; previews are single-use.
func takeClusterPreview(id string) (clusterPreview, bool) {
	clusterPreviewMu.Lock()
	defer clusterPreviewMu.Unlock()
	pv, ok := clusterPreviews[id]
	delete(clusterPreviews, id)
	if ok && time.Since(pv.createdAt) > 30*time.Minute {
		return clusterPreview{}, false
	}
	return pv, ok
}

// ---- journal ----

type clusterStep struct {
	At     time.Time `json:"at"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Detail string    `json:"detail,omitempty"`
}

type clusterOp struct {
	ID             string        `json:"id"`
	Target         string        `json:"target"`
	Action         string        `json:"action"` // install, remove, recover
	State          string        `json:"state"`
	PackageDigest  string        `json:"package_digest,omitempty"`
	OriginalDigest string        `json:"original_digest,omitempty"`
	OriginalSize   int64         `json:"original_size,omitempty"`
	Message        string        `json:"message,omitempty"`
	Next           string        `json:"next"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      time.Time     `json:"updated_at"`
	History        []clusterStep `json:"history"`
}

func (op clusterOp) terminal() bool {
	switch op.State {
	case c6waInstalled, c6waRemoved, c6waRecovered, c6waFailed:
		return true
	}
	return false
}

// clusterJournalOverride points the journal at a temporary file in tests.
var clusterJournalOverride string

var clusterJournalMu sync.Mutex

func clusterJournalFile() string {
	if clusterJournalOverride != "" {
		return clusterJournalOverride
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "iDriveDeck", "cluster6wa-journal.json")
}

// The journal records progress without credentials: target identity, package
// digest, backup evidence and state transitions only.
func loadClusterOps() []clusterOp {
	name := clusterJournalFile()
	if name == "" {
		return nil
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil
	}
	var ops []clusterOp
	if err := json.Unmarshal(data, &ops); err != nil {
		return nil
	}
	return ops
}

func saveClusterOp(op *clusterOp) error {
	clusterJournalMu.Lock()
	defer clusterJournalMu.Unlock()
	name := clusterJournalFile()
	if name == "" {
		return errors.New("no configuration directory is available to persist the operation journal")
	}
	ops := loadClusterOps()
	replaced := false
	for i := range ops {
		if ops[i].ID == op.ID {
			ops[i] = *op
			replaced = true
		}
	}
	if !replaced {
		ops = append(ops, *op)
	}
	data, err := json.MarshalIndent(ops, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(name), ".cluster6wa-journal-*")
	if err != nil {
		return err
	}
	tempName := tmp.Name()
	defer os.Remove(tempName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, name)
}

func targetClusterOps(ops []clusterOp, target string) []clusterOp {
	var out []clusterOp
	for _, op := range ops {
		if op.Target == target {
			out = append(out, op)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func latestClusterOp(ops []clusterOp) *clusterOp {
	if len(ops) == 0 {
		return nil
	}
	op := ops[0]
	return &op
}

// clusterRecoveryDigest returns the recorded digest of the original mm-ipod
// from the newest operation that captured one.
func clusterRecoveryDigest(ops []clusterOp) (string, bool) {
	for _, op := range ops {
		if op.OriginalDigest != "" {
			return op.OriginalDigest, true
		}
	}
	return "", false
}

func newClusterOp(target, action, pkgDigest string) clusterOp {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	now := time.Now()
	return clusterOp{
		ID: "op-" + hex.EncodeToString(nonce[:]), Target: target, Action: action,
		State: c6waPlanned, PackageDigest: pkgDigest, Next: c6waNextPreview,
		CreatedAt: now, UpdatedAt: now,
	}
}

// step persists one transition before the next external effect, so an
// interruption between any two steps is recoverable from the journal.
func (op *clusterOp) step(to, detail string) error {
	op.History = append(op.History, clusterStep{At: time.Now(), From: op.State, To: to, Detail: detail})
	op.State = to
	op.UpdatedAt = time.Now()
	return saveClusterOp(op)
}

func (op *clusterOp) fail(to, message, next string) error {
	op.Message = message
	op.Next = next
	return op.step(to, message)
}

// failErr persists a failure transition and reports it as an error, so every
// non-success outcome reaches the caller with its message.
func (op *clusterOp) failErr(to, message, next string) (clusterOp, error) {
	if err := op.fail(to, message, next); err != nil {
		return *op, err
	}
	return *op, errors.New(message)
}

// ---- head-unit operations ----

func readHUFile(r remoteRunner, name string) ([]byte, error) {
	data, err := r.run("cat "+name, nil, cluster6waMaxRead)
	if err != nil {
		return nil, fmt.Errorf("could not read %s: %w", name, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%s is empty", name)
	}
	return data, nil
}

func clusterStage(r remoteRunner, pkg *clusterPackage, names []string) (string, func(), error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", nil, err
	}
	stage := cluster6waStageRoot + "/cluster6wa-" + hex.EncodeToString(nonce[:])
	if _, err := r.run("umask 077; mkdir "+stage, nil, 512); err != nil {
		return "", nil, fmt.Errorf("could not create the Cluster Navigation staging folder: %w", err)
	}
	needsBin := false
	for _, name := range names {
		if strings.HasPrefix(name, "bin/") {
			needsBin = true
		}
	}
	if needsBin {
		if _, err := r.run("umask 077; mkdir "+stage+"/bin", nil, 512); err != nil {
			return "", nil, err
		}
	}
	cleanup := func() {
		command := "rm -f"
		for _, name := range names {
			command += " " + path.Join(stage, name)
		}
		if needsBin {
			command += "; rmdir " + stage + "/bin"
		}
		_, _ = r.run(command+"; rmdir "+stage, nil, 512)
	}
	for _, name := range names {
		content := pkg.files[name]
		if len(content) == 0 {
			cleanup()
			return "", nil, fmt.Errorf("the imported release is missing %s", name)
		}
		remote := path.Join(stage, name)
		if _, err := r.run("umask 077; set -C; cat > "+remote, content, 512); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("could not stage %s: %w", name, err)
		}
		actual, err := r.run("cat "+remote, nil, len(content)+1)
		if err != nil || !bytes.Equal(content, actual) {
			cleanup()
			return "", nil, fmt.Errorf("Cluster Navigation upload verification failed for %s", name)
		}
	}
	return stage, cleanup, nil
}

// clusterInstall records the recovery evidence (the original mm-ipod digest)
// before any change, applies the reviewed install.sh, and verifies the
// observed state independently of the script exit status.
func clusterInstall(r remoteRunner, target string, pkg *clusterPackage) (clusterOp, error) {
	op := newClusterOp(target, "install", pkg.digest)
	if err := saveClusterOp(&op); err != nil {
		return op, err
	}
	original, err := readHUFile(r, c6waMMIPod)
	if err != nil {
		return op.failErr(c6waFailed, "The recovery evidence could not be recorded: "+err.Error(), c6waNextPreview)
	}
	if len(original) <= 10000 || bytes.HasPrefix(original, []byte("#!")) || bytes.Contains(original, []byte("carplay-6wa")) {
		return op.failErr(c6waFailed, "The launcher is not the stock original; refusing to record it as the recovery backup. "+clusterManualRecovery, c6waNextManual)
	}
	op.OriginalDigest, op.OriginalSize = digest(original), int64(len(original))
	if err := op.step(c6waBackupRecorded, "original mm-ipod digest recorded before any change"); err != nil {
		return op, err
	}
	stage, cleanup, err := clusterStage(r, pkg, clusterInstallFiles)
	if err != nil {
		return op.failErr(c6waFailed, err.Error(), c6waNextPreview)
	}
	defer cleanup()
	if err := op.step(c6waApplying, "running the reviewed install.sh from the staged snapshot"); err != nil {
		return op, err
	}
	output, scriptErr := r.run("/bin/sh "+stage+"/install.sh", nil, 32<<10)
	if err := op.step(c6waVerifying, "comparing the observed state with the package and backup evidence"); err != nil {
		return op, err
	}
	problems := verifyClusterInstalled(r, pkg, op.OriginalDigest)
	fields, profileErr := collectClusterProfile(r)
	state := "unknown"
	if profileErr == nil {
		state = clusterStateOf(fields)
	}
	if scriptErr == nil && profileErr == nil && state == "managed" && len(problems) == 0 {
		op.Message = "Installed and verified. Power-cycle the head unit while parked, then start a route in Google Maps or Apple Maps."
		op.Next = c6waNextRestart
		return op, op.step(c6waAwaitingRestart, "installation verified; awaiting restart evidence")
	}
	// Uncertain outcome: decide between "nothing changed" and recovery by
	// observing the launcher, never by the exit status alone.
	if current, err := readHUFile(r, c6waMMIPod); err == nil && digest(current) == op.OriginalDigest && state == "stock" {
		detail := firstClusterDetail(scriptErr, output)
		return op.failErr(c6waFailed, "install.sh reported an error and nothing was changed: "+detail, c6waNextPreview)
	}
	detail := firstClusterDetail(scriptErr, output)
	if profileErr != nil {
		detail = "the head unit stopped responding during verification: " + profileErr.Error()
	} else if len(problems) > 0 {
		detail += " verification: " + strings.Join(problems, "; ")
	}
	return op.failErr(c6waRecoveryRequired, "The installation outcome is uncertain. "+detail, c6waNextRecover)
}

func verifyClusterInstalled(r remoteRunner, pkg *clusterPackage, originalDigest string) []string {
	var problems []string
	expect := func(name, want string, what string) {
		data, err := readHUFile(r, name)
		if err != nil {
			problems = append(problems, what+": "+err.Error())
			return
		}
		if digest(data) != want {
			problems = append(problems, what+": digest mismatch")
		}
	}
	expect(c6waMMIPod, digest(pkg.files["bin/mm-ipod-wrapper.sh"]), "the installed launcher is not the package wrapper")
	expect(c6waOriginal, originalDigest, "the preserved original does not match the recorded backup evidence")
	expect(c6waManagedDir+"/librghook.so", digest(pkg.files["bin/librghook.so"]), "the hook does not match the package")
	expect(c6waManagedDir+"/hud6wa_probe", digest(pkg.files["bin/hud6wa_probe"]), "the renderer does not match the package")
	return problems
}

// clusterRemove removes a verified managed installation and verifies the
// restored original against the recorded evidence before declaring success.
func clusterRemove(r remoteRunner, target string, pkg *clusterPackage, ops []clusterOp) (clusterOp, error) {
	op := newClusterOp(target, "remove", pkg.digest)
	if err := saveClusterOp(&op); err != nil {
		return op, err
	}
	original, err := readHUFile(r, c6waOriginal)
	if err != nil {
		return op.failErr(c6waFailed, "The preserved original could not be read: "+err.Error(), c6waNextPreview)
	}
	sum := digest(original)
	if recorded, ok := clusterRecoveryDigest(ops); ok && recorded != sum {
		return op.failErr(c6waFailed, "The preserved original does not match the digest recorded at install time; removal is blocked for manual investigation. "+clusterManualRecovery, c6waNextManual)
	}
	op.OriginalDigest, op.OriginalSize = sum, int64(len(original))
	if err := op.step(c6waBackupRecorded, "preserved original digest recorded before removal"); err != nil {
		return op, err
	}
	stage, cleanup, err := clusterStage(r, pkg, clusterRemoveFiles)
	if err != nil {
		return op.failErr(c6waFailed, err.Error(), c6waNextPreview)
	}
	defer cleanup()
	if err := op.step(c6waApplying, "running the reviewed uninstall.sh"); err != nil {
		return op, err
	}
	output, scriptErr := r.run("/bin/sh "+stage+"/uninstall.sh", nil, 32<<10)
	// Verify the original state independently of the exit status.
	fields, profileErr := collectClusterProfile(r)
	state := "unknown"
	if profileErr == nil {
		state = clusterStateOf(fields)
	}
	restored, readErr := readHUFile(r, c6waMMIPod)
	if scriptErr == nil && profileErr == nil && readErr == nil && state == "stock" && digest(restored) == sum {
		op.Message = "Removed and verified: the original mm-ipod is back in place. Power-cycle the head unit while parked; CarPlay is stock again."
		op.Next = c6waNextRestart
		return op, op.step(c6waRemoved, "original state verified; package removed")
	}
	detail := firstClusterDetail(scriptErr, output)
	if profileErr != nil {
		detail = "the head unit stopped responding during verification: " + profileErr.Error()
	} else if readErr != nil {
		detail += " the restored launcher could not be read: " + readErr.Error()
	} else if digest(restored) != sum {
		detail += " the restored launcher does not match the preserved original"
	} else if state != "stock" {
		detail += fmt.Sprintf(" the observed state is %q, not stock", state)
	}
	return op.failErr(c6waRecoveryRequired, "The removal outcome is uncertain. "+detail, c6waNextRecover)
}

const clusterRecoveryScript = `mount -uw /fs/sda0 || exit 1
mv /fs/sda0/opt/conn/bin/carplay/mm-ipod.real /fs/sda0/opt/conn/bin/carplay/mm-ipod || { mount -ur /fs/sda0; exit 1; }
chmod 755 /fs/sda0/opt/conn/bin/carplay/mm-ipod
mount -ur /fs/sda0
echo cluster6wa-recovery=done
`

// clusterRecover restores the verified original after an interruption. It
// requires the digest recorded by a previous operation; without that
// evidence, recovery is manual.
func clusterRecover(r remoteRunner, target string, pkg *clusterPackage, ops []clusterOp, state string) (clusterOp, error) {
	recorded, ok := clusterRecoveryDigest(ops)
	if !ok {
		return clusterOp{}, errors.New("recovery requires the digest recorded by a previous iDriveDeck operation. " + clusterManualRecovery)
	}
	op := newClusterOp(target, "recover", pkg.digest)
	op.OriginalDigest = recorded
	if err := saveClusterOp(&op); err != nil {
		return op, err
	}
	original, err := readHUFile(r, c6waOriginal)
	if err != nil {
		return op.failErr(c6waRecoveryRequired, "The preserved original could not be read: "+err.Error(), c6waNextManual)
	}
	if digest(original) != recorded {
		return op.failErr(c6waRecoveryRequired, "The preserved original does not match the recorded backup evidence; automatic recovery is refused. "+clusterManualRecovery, c6waNextManual)
	}
	if err := op.step(c6waBackupRecorded, "preserved original matches the recorded backup evidence"); err != nil {
		return op, err
	}
	switch state {
	case "interrupted":
		if err := op.step(c6waApplying, "restoring the preserved original over the missing launcher"); err != nil {
			return op, err
		}
		if _, err := r.run("/bin/sh -s", []byte(clusterRecoveryScript), 512); err != nil {
			return op.failErr(c6waRecoveryRequired, "The restore command failed: "+err.Error(), c6waNextManual)
		}
	default: // damaged or managed wrapper: let the reviewed uninstaller restore
		stage, cleanup, err := clusterStage(r, pkg, clusterRemoveFiles)
		if err != nil {
			return op.failErr(c6waRecoveryRequired, err.Error(), c6waNextManual)
		}
		defer cleanup()
		if err := op.step(c6waApplying, "running the reviewed uninstall.sh to restore the original"); err != nil {
			return op, err
		}
		if _, err := r.run("/bin/sh "+stage+"/uninstall.sh", nil, 32<<10); err != nil {
			return op.failErr(c6waRecoveryRequired, "The uninstaller failed during recovery: "+err.Error(), c6waNextManual)
		}
	}
	fields, profileErr := collectClusterProfile(r)
	restored, readErr := readHUFile(r, c6waMMIPod)
	if profileErr == nil && readErr == nil && clusterStateOf(fields) == "stock" && digest(restored) == recorded {
		op.Message = "Recovered and verified: the original mm-ipod is back in place. Power-cycle the head unit while parked."
		op.Next = c6waNextNone
		return op, op.step(c6waRecovered, "target returned to the verified original state")
	}
	detail := ""
	if profileErr != nil {
		detail = "the head unit stopped responding during verification: " + profileErr.Error()
	} else if readErr != nil {
		detail = "the restored launcher could not be read: " + readErr.Error()
	} else {
		detail = "the observed state did not verify as the original"
	}
	return op.failErr(c6waRecoveryRequired, "The recovery outcome is uncertain: "+detail+". "+clusterManualRecovery, c6waNextManual)
}

func firstClusterDetail(err error, output []byte) string {
	detail := strings.TrimSpace(string(output))
	if err != nil {
		if detail == "" {
			return err.Error()
		}
		return err.Error() + ": " + detail
	}
	return detail
}

// ---- request handling ----

func performClusterRequest(in request) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	if in.EntryNav {
		return fail(errors.New("The 6WA cluster option requires an NBT Evo head unit."))
	}
	switch in.Cluster {
	case "check":
	case "preview":
		if in.ClusterOp != "install" && in.ClusterOp != "remove" && in.ClusterOp != "recover" {
			return fail(errors.New("Choose one Cluster Navigation operation at a time."))
		}
	case "confirm":
		if in.ClusterToken == "" {
			return fail(errors.New("The confirmation is not bound to a preview. Check the status and preview the operation again."))
		}
	default:
		return fail(errors.New("Unknown Cluster Navigation operation."))
	}
	if in.Cluster == "preview" {
		if _, err := ensureClusterPackage(in.ClusterPackage); err != nil {
			return fail(err)
		}
	}
	runner, target, kernel, trust, err := dialTarget(&in)
	if trust != nil {
		return *trust
	}
	if err != nil {
		return fail(err)
	}
	defer runner.client.Close()
	if !isNBTPlatform(kernel) {
		return fail(errors.New("The head unit must report QNX 6.5.0 ARM."))
	}
	runner.commandTimeout = 90 * time.Second
	return performCluster(in, runner, target.Head)
}

func performCluster(in request, r remoteRunner, head string) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	target := head + " " + in.Fingerprint
	fields, err := collectClusterProfile(r)
	if err != nil {
		return fail(fmt.Errorf("could not read the CarPlay state from the head unit: %w", err))
	}
	state := clusterStateOf(fields)
	ops := targetClusterOps(loadClusterOps(), target)
	switch in.Cluster {
	case "check":
		return clusterCheckOutcome(head, target, state, fields, in.ClusterConfirmed, ops)
	case "preview":
		pkg, err := ensureClusterPackage(in.ClusterPackage)
		if err != nil {
			return fail(err)
		}
		return clusterPreviewOutcome(in, r, head, target, pkg, state, fields, ops)
	case "confirm":
		return clusterConfirmOutcome(in, r, head, target, state, fields, ops)
	}
	return fail(errors.New("Unknown Cluster Navigation operation."))
}

func clusterCheckOutcome(head, target, state string, fields map[string][]string, confirmed bool, ops []clusterOp) outcome {
	// Promote a pending restart when post-restart evidence is observable:
	// the renderer log lives in RAM and only reappears after a power cycle
	// with a CarPlay session.
	if op := latestClusterOp(ops); op != nil && op.State == c6waAwaitingRestart && state == "managed" &&
		clusterFieldValue(fields, "renderlog") == "present" {
		mutated := *op
		mutated.Message = "Restart evidence observed: the renderer ran after the power cycle."
		mutated.Next = c6waNextNone
		if err := mutated.step(c6waInstalled, "post-restart renderer evidence recorded"); err == nil {
			ops = targetClusterOps(loadClusterOps(), target)
		}
	}
	ev := evaluateCluster(state, fields, confirmed, ops)
	return outcome{State: "checked", Message: clusterSummary(head, state, ev), Actions: ev.Actions}
}

func clusterSummary(head, state string, ev clusterEval) string {
	var out bytes.Buffer
	fmt.Fprintf(&out, "CarPlay Navigation → 6WA Cluster: %s\n", strings.ToUpper(ev.Status))
	fmt.Fprintf(&out, "Target: %s\n", head)
	fmt.Fprintf(&out, "Start a route in Google Maps or Apple Maps on the iPhone; the next turn, street and distance appear on the 6WA cluster over wireless CarPlay.\n")
	fmt.Fprintf(&out, "CarPlay state: %s\n", state)
	for _, reason := range ev.Reasons {
		fmt.Fprintf(&out, "- %s\n", reason)
	}
	out.WriteString("Evidence:\n")
	for _, field := range ev.Evidence {
		if field.State == "observed" {
			fmt.Fprintf(&out, "- %s: %s\n", field.Name, field.Value)
		} else {
			fmt.Fprintf(&out, "- %s: %s (%s)\n", field.Name, field.State, field.Reason)
		}
	}
	return strings.TrimRight(out.String(), "\n")
}

func clusterPreviewOutcome(in request, r remoteRunner, head, target string, pkg *clusterPackage, state string, fields map[string][]string, ops []clusterOp) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	ev := evaluateCluster(state, fields, in.ClusterConfirmed, ops)
	var action string
	switch in.ClusterOp {
	case "install":
		action = "install"
		if state != "stock" || ev.Status != "available" {
			return fail(fmt.Errorf("installation is not permitted: the observed state is %q (%s). %s", state, ev.Status, strings.Join(ev.Reasons, " ")))
		}
	case "remove":
		action = "remove"
		managed := state == "managed" || (state == "conflicting" && clusterFieldValue(fields, "launcher") == "wrapper6wa")
		if !managed {
			return fail(fmt.Errorf("removal is permitted only for a verified managed installation; the observed state is %q", state))
		}
		// The preserved original must still match the install-time evidence.
		if recorded, ok := clusterRecoveryDigest(ops); ok {
			original, err := readHUFile(r, c6waOriginal)
			if err != nil {
				return fail(err)
			}
			if digest(original) != recorded {
				return fail(errors.New("the preserved original does not match the digest recorded at install time; removal is blocked for manual investigation. " + clusterManualRecovery))
			}
		}
	case "recover":
		action = "recover"
		latest := latestClusterOp(ops)
		recoverable := state == "interrupted" || state == "damaged" ||
			(state == "managed" && latest != nil && latest.State == c6waRecoveryRequired)
		if !recoverable {
			return fail(fmt.Errorf("recovery is offered only after an interrupted, damaged or uncertain operation; the observed state is %q", state))
		}
		recorded, ok := clusterRecoveryDigest(ops)
		if !ok {
			return fail(errors.New("recovery requires the digest recorded by a previous iDriveDeck operation on this machine. " + clusterManualRecovery))
		}
		original, err := readHUFile(r, c6waOriginal)
		if err != nil {
			return fail(err)
		}
		if digest(original) != recorded {
			return fail(errors.New("the preserved original does not match the recorded backup evidence; automatic recovery is refused. " + clusterManualRecovery))
		}
	default:
		return fail(errors.New("Choose one Cluster Navigation operation at a time."))
	}
	token := storeClusterPreview(clusterPreview{
		action: action, pkgDigest: pkg.digest, head: head,
		fingerprint: in.Fingerprint, stateHash: clusterStateHash(fields),
	})
	if token == "" {
		return fail(errors.New("could not bind the preview; try again"))
	}
	return outcome{State: "preview", Token: token, Message: clusterPreviewText(action, head, pkg, state, ev)}
}

func clusterPreviewText(action, head string, pkg *clusterPackage, state string, ev clusterEval) string {
	var out bytes.Buffer
	fmt.Fprintf(&out, "Preview — %s Cluster Navigation (carplay-6wa)\n", action)
	fmt.Fprintf(&out, "Target: %s (SSH fingerprint confirmed)\n", head)
	fmt.Fprintf(&out, "Package: %s, SHA-256 %s\n", pkg.name, pkg.digest)
	fmt.Fprintf(&out, "Observed state: %s\n", state)
	for _, reason := range ev.Reasons {
		fmt.Fprintf(&out, "- %s\n", reason)
	}
	switch action {
	case "install":
		out.WriteString("Changes: the reviewed install.sh moves /fs/sda0/opt/conn/bin/carplay/mm-ipod aside as mm-ipod.real and installs the wrapper in its place; librghook.so and hud6wa_probe are copied to /fs/sda0/opt/carplay-6wa. The digest of the original mm-ipod is recorded before any change.\n")
		out.WriteString("Restart: power-cycle the head unit while parked after installation.\n")
	case "remove":
		out.WriteString("Changes: the reviewed uninstall.sh puts the preserved original mm-ipod back and removes /fs/sda0/opt/carplay-6wa. The restored launcher is verified against the recorded digest.\n")
		out.WriteString("Restart: power-cycle the head unit while parked after removal.\n")
	case "recover":
		out.WriteString("Changes: restore the preserved original mm-ipod after an interrupted operation and verify it against the digest recorded before the change.\n")
		out.WriteString("Restart: power-cycle the head unit while parked after recovery.\n")
	}
	out.WriteString("The confirmation is bound to this target, package digest and observed state; any change invalidates it.")
	return out.String()
}

func clusterConfirmOutcome(in request, r remoteRunner, head, target, state string, fields map[string][]string, ops []clusterOp) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	pv, ok := takeClusterPreview(in.ClusterToken)
	if !ok {
		return fail(errors.New("This confirmation is no longer bound to a preview; it was already used, expired, or the installer restarted. Check the status and preview again."))
	}
	if pv.head != head || pv.fingerprint != in.Fingerprint {
		return fail(errors.New("The confirmation is bound to a different head unit. Check the status and preview again."))
	}
	if clusterStateHash(fields) != pv.stateHash {
		return fail(errors.New("The head-unit state changed since the preview; the preview was invalidated. Check the status and preview the operation again."))
	}
	pkg, err := importedClusterPackage(pv.pkgDigest)
	if err != nil {
		return fail(err)
	}
	var op clusterOp
	switch pv.action {
	case "install":
		if state == "managed" {
			return outcome{State: "installed", Message: "Cluster Navigation is already installed and verified on this target. Power-cycle the head unit while parked if you have not yet."}
		}
		op, err = clusterInstall(r, target, pkg)
	case "remove":
		op, err = clusterRemove(r, target, pkg, ops)
	case "recover":
		op, err = clusterRecover(r, target, pkg, ops, state)
	default:
		return fail(errors.New("The preview is bound to an unknown operation."))
	}
	message := op.Message
	if message == "" && err != nil {
		message = err.Error()
	}
	result := outcome{State: op.State, Message: message}
	switch op.State {
	case c6waAwaitingRestart, c6waRemoved, c6waRecovered, c6waInstalled:
		if message == "" {
			result.Message = "The operation completed."
		}
	default:
		result.Message = message
	}
	return result
}
