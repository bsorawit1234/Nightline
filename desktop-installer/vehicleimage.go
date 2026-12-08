package main

// Custom vehicle image (project Nightline).
//
// One additional option in this installer: replace the 2D hero picture on the
// My Vehicle tile of an NBT Evo (ID6) head unit, either with a picture of the
// driver's own car or with another factory hero already present on the unit.
//
// The rules this file enforces are the ones the community how-tos skip. Every
// path is discovered on the target and never assumed; the stock state is proven
// by comparing the live picture with the signed repository copy; the factory
// picture is preserved by a rename-over, so no stock file is edited in place;
// every write is verified by a digest read back from the head unit, never by an
// exit status; and a write that verifies but is not seen on the screen is
// recorded as unsupported instead of installed.

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // Prepare accepts a GIF photograph
	_ "image/jpeg" // Prepare accepts a JPEG photograph
	"image/png"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The hero picture the ID6 HMI expects: 378 × 243, 8-bit truecolour with
// alpha, non-interlaced, on a transparent background. Three independent
// sources agree on this; it is enforced here rather than trusted.
const (
	heroWidth      = 378
	heroHeight     = 243
	heroMaxPicture = 4 << 20
	// heroRequestMaxBody covers base64 of a maximum-size picture plus JSON.
	heroRequestMaxBody = 8 << 20
	heroStageRoot      = "/fs/sda1/opt"
	heroLiveRoot       = "/fs/sda0/opt/hmi"
	heroRepoRoot       = "/fs/sda0/repository/istep/opt/hmi"
)

// Operation states. Install: planned → backup_recorded → applying → verifying
// → awaiting_visible → installed. A write that verifies but is not seen on the
// screen ends in unsupported; uncertain outcomes land in recovery_required.
const (
	heroPlanned          = "planned"
	heroBackupRecorded   = "backup_recorded"
	heroApplying         = "applying"
	heroVerifying        = "verifying"
	heroAwaitingVisible  = "awaiting_visible"
	heroInstalled        = "installed"
	heroRemoved          = "removed"
	heroRecovered        = "recovered"
	heroUnsupported      = "unsupported"
	heroFailed           = "failed"
	heroRecoveryRequired = "recovery_required"
)

const (
	heroNextPreview = "present a fresh preview before starting again"
	heroNextLook    = "restart iDrive while parked, look at the My Vehicle tile, then report what you see"
	heroNextRecover = "recheck this target, then offer recovery"
	heroNextManual  = "preserve the evidence; manual recovery required"
	heroNextBlocked = "installation stays blocked on this head unit"
	heroNextNone    = ""
)

const heroManualRecovery = "Manual recovery over SSH: mount -uw /fs/sda0; put the factory picture back over the live path (the signed copy is under /fs/sda0/repository/istep/opt/hmi/); mount -ur /fs/sda0"

// heroField reuses the evidence shape of the 6WA profile.
type heroField = clusterField

// ---- discovery ----

// heroCandidate is one hero asset discovered on the head unit. Paths come from
// the unit; nothing about them is assumed.
type heroCandidate struct {
	Path     string
	RepoPath string
	Series   string
	Brand    string
	Line     string
	Tree     string
	Form     string // file | directory
	Kind     string // file | dir | symlink | missing
	Size     int64
	Backup   bool
	Leftover bool // a .new file from an interrupted operation
	Repo     bool
	RepoSize int64
}

type heroProfile struct {
	Firmware   string
	Candidates []heroCandidate
}

// heroTarget is a candidate for the confirmed series together with the bytes
// the head unit actually returned, so the state is decided by digest rather
// than by presence alone.
type heroTarget struct {
	heroCandidate
	LiveDigest   string
	LiveSize     int64
	BackupDigest string
	RepoDigest   string
}

// The profile script uses only utilities the reviewed 6WA package already
// relies on (test, cat, wc, sed, find). It always exits zero so partial
// evidence is still reported. Both the file form (hero_myvehicle_F22) and the
// directory form (hero_myvehicle_F36/id6hero_f36.png) are enumerated, and the
// search covers the whole HMI tree so an asset living in widgetasset rather
// than assetDB is not missed.
const heroProfileScript = `size() { set -- $(wc -c < "$1" 2>/dev/null); echo "${1:-0}"; }
repo() { echo "$1" | sed 's|^/fs/sda0/opt/hmi/|/fs/sda0/repository/istep/opt/hmi/|'; }
echo "firmware=$(cat /opt/sys/etc/nbt_version.txt 2>/dev/null)"
for p in $(find /fs/sda0/opt/hmi -name 'hero_myvehicle_*' 2>/dev/null) $(find /fs/sda0/opt/hmi -iname 'id6hero*' 2>/dev/null); do
echo "hero_path=$p"
if test -L "$p"; then echo hero_kind=symlink
elif test -d "$p"; then echo hero_kind=dir
elif test -e "$p"; then echo hero_kind=file; echo "hero_size=$(size "$p")"
else echo hero_kind=missing; fi
if test -e "$p.orig"; then echo hero_backup=present; echo "hero_backup_size=$(size "$p.orig")"; else echo hero_backup=absent; fi
if test -e "$p.new"; then echo hero_new=present; else echo hero_new=absent; fi
r=$(repo "$p")
echo "hero_repo_path=$r"
if test -e "$r"; then echo hero_repo=present; echo "hero_repo_size=$(size "$r")"; else echo hero_repo=absent; fi
done
echo profile=done
`

func collectHeroProfile(r remoteRunner) (heroProfile, error) {
	out, err := r.run("/bin/sh -s", []byte(heroProfileScript), 64<<10)
	if err != nil {
		return heroProfile{}, err
	}
	return parseHeroProfile(out)
}

// parseHeroProfile groups the flat key=value stream into candidate records. A
// record starts at hero_path; the keys are not index-aligned because some are
// conditional, so the stream is parsed sequentially. The same find also
// returns the .orig and .new siblings, which are folded into their base
// candidate — that is how a live path that has gone missing is still
// discovered, with its preserved copy as the evidence.
func parseHeroProfile(out []byte) (heroProfile, error) {
	var prof heroProfile
	var current *heroCandidate
	done := false
	flush := func() {
		if current != nil {
			prof.Candidates = append(prof.Candidates, *current)
			current = nil
		}
	}
	for _, line := range strings.Split(string(out), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if current == nil && key != "profile" && key != "firmware" && key != "hero_path" {
			continue
		}
		switch key {
		case "profile":
			done = value == "done"
		case "firmware":
			prof.Firmware = value
		case "hero_path":
			flush()
			c := heroCandidate{Path: value, RepoPath: heroRepoPathFor(value)}
			c.Series, c.Brand, c.Line, c.Tree, c.Form = describeHeroPath(value)
			current = &c
		case "hero_kind":
			current.Kind = value
			if value == "dir" {
				current.Form = "directory"
			}
		case "hero_size":
			current.Size = heroParseSize(value)
		case "hero_backup":
			current.Backup = value == "present"
		case "hero_new":
			current.Leftover = value == "present"
		case "hero_repo":
			current.Repo = value == "present"
		case "hero_repo_size":
			current.RepoSize = heroParseSize(value)
		case "hero_repo_path":
			if current.RepoPath == "" {
				current.RepoPath = value
			}
		}
	}
	flush()
	if !done {
		return heroProfile{}, errors.New("the head unit returned an incomplete vehicle-image profile")
	}
	prof.Candidates = heroFoldSiblings(prof.Candidates)
	sort.Slice(prof.Candidates, func(i, j int) bool { return prof.Candidates[i].Path < prof.Candidates[j].Path })
	return prof, nil
}

// heroFoldSiblings turns <base>.orig and <base>.new records into evidence on
// the base candidate, synthesizing the base when the live path itself is gone.
func heroFoldSiblings(in []heroCandidate) []heroCandidate {
	out := make([]heroCandidate, 0, len(in))
	index := map[string]int{}
	for _, c := range in {
		base, sibling := c.Path, ""
		switch {
		case strings.HasSuffix(base, ".orig"):
			base, sibling = strings.TrimSuffix(base, ".orig"), "backup"
		case strings.HasSuffix(base, ".new"):
			base, sibling = strings.TrimSuffix(base, ".new"), "leftover"
		}
		if sibling == "" {
			index[c.Path] = len(out)
			out = append(out, c)
			continue
		}
		at, ok := index[base]
		if !ok {
			synthesized := heroCandidate{Path: base, Kind: "missing", RepoPath: heroRepoPathFor(base)}
			synthesized.Series, synthesized.Brand, synthesized.Line, synthesized.Tree, synthesized.Form = describeHeroPath(base)
			index[base] = len(out)
			out = append(out, synthesized)
			at = index[base]
		}
		if sibling == "backup" {
			out[at].Backup = true
		} else {
			out[at].Leftover = true
		}
	}
	return out
}

// heroRepoPathFor maps a live HMI path onto its signed repository copy. The
// mapping is derived here rather than trusted from the shell, so the two can
// be compared.
func heroRepoPathFor(live string) string {
	if !strings.HasPrefix(live, heroLiveRoot+"/") {
		return ""
	}
	return heroRepoRoot + strings.TrimPrefix(live, heroLiveRoot)
}

func heroParseSize(value string) int64 {
	var n int64
	for _, c := range value {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

// These patterns admit only the characters an HMI asset path can contain, so a
// discovered path can never carry shell metacharacters into a command.
var (
	heroLivePattern = regexp.MustCompile(`^/fs/sda0/opt/hmi/[A-Za-z0-9_.+-/]+$`)
	heroRepoPattern = regexp.MustCompile(`^/fs/sda0/repository/istep/opt/hmi/[A-Za-z0-9_.+-/]+$`)
)

func safeHeroPath(p string) bool {
	return heroLivePattern.MatchString(p) && !strings.Contains(p, "..")
}

func safeHeroRepoPath(p string) bool {
	return heroRepoPattern.MatchString(p) && !strings.Contains(p, "..")
}

// describeHeroPath reads series, brand, line and asset form out of a
// discovered path: …/opt/hmi/<tree>/data/ro/<brand>/<line>/…/Heroes/<name>.
func describeHeroPath(p string) (series, brand, line, tree, form string) {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) > 4 {
		tree = parts[4] // fs sda0 opt hmi <tree>
	}
	for i, part := range parts {
		if part == "ro" && i+2 < len(parts) {
			brand, line = parts[i+1], parts[i+2]
			break
		}
	}
	base := path.Base(p)
	if s, ok := heroSeriesOf(base); ok {
		return s, brand, line, tree, "file"
	}
	if strings.HasPrefix(strings.ToLower(base), "id6hero") {
		if s, ok := heroSeriesOf(path.Base(path.Dir(p))); ok {
			return s, brand, line, tree, "directory"
		}
	}
	return "", brand, line, tree, ""
}

func heroSeriesOf(name string) (string, bool) {
	const prefix = "hero_myvehicle_"
	if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
		return strings.ToUpper(name[len(prefix):]), true
	}
	return "", false
}

// heroSeriesList returns the distinct file-form series this unit carries, so
// the driver can match the list against their own coded series.
func heroSeriesList(prof heroProfile) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range prof.Candidates {
		if c.Series == "" || c.Form != "file" || seen[c.Series] {
			continue
		}
		seen[c.Series] = true
		out = append(out, c.Series)
	}
	sort.Strings(out)
	return out
}

// heroTargetsFor selects the writable candidates for one confirmed series and
// reads the bytes needed to decide the state. Directory-form assets are
// reported, never written (the shape gate). A candidate whose live path has
// gone missing is kept, with an empty digest, because that is exactly the
// interrupted state the recovery ladder exists for.
func heroTargetsFor(r remoteRunner, prof heroProfile, series string) ([]heroTarget, []string, error) {
	var targets []heroTarget
	var directoryForm []string
	for _, c := range prof.Candidates {
		if c.Series != series {
			continue
		}
		if c.Form != "file" {
			directoryForm = append(directoryForm, c.Path)
			continue
		}
		if !safeHeroPath(c.Path) {
			return nil, directoryForm, fmt.Errorf("the discovered path %s is not a valid HMI asset path", c.Path)
		}
		t := heroTarget{heroCandidate: c}
		if c.Kind == "file" {
			// find reported a regular file, so a read failure is a real
			// problem rather than an absent asset.
			data, err := readHUFile(r, c.Path)
			if err != nil {
				return nil, directoryForm, err
			}
			// The profile measured this file with wc -c; a shorter read means
			// the transfer was truncated, and a truncated picture must never
			// be written over a good one or compared against a digest.
			if c.Size > 0 && int64(len(data)) != c.Size {
				return nil, directoryForm, fmt.Errorf("%s could not be read completely: the head unit reports %d bytes, %d arrived", c.Path, c.Size, len(data))
			}
			t.LiveDigest, t.LiveSize = digest(data), int64(len(data))
		}
		if c.Backup {
			if data, err := readHUFile(r, c.Path+".orig"); err == nil {
				t.BackupDigest = digest(data)
			}
		}
		// The repository copy is the recovery rung of last resort and the
		// evidence that the unit is stock, so it is always attempted; an
		// absent copy leaves the state unproven rather than guessing.
		if safeHeroRepoPath(c.RepoPath) {
			if data, err := readHUFile(r, c.RepoPath); err == nil && (c.RepoSize == 0 || int64(len(data)) == c.RepoSize) {
				t.RepoDigest, t.Repo = digest(data), true
			}
		}
		targets = append(targets, t)
	}
	return targets, directoryForm, nil
}

// ---- picture validation and preparation ----

type heroPicture struct {
	data   []byte
	digest string
	width  int
	height int
}

// pngHeader is read from the chunks directly: image/png reports neither the
// bit depth nor the interlace method, and it accepts interlaced input, so the
// standard decoder cannot enforce the head unit's spec.
type pngHeader struct {
	width, height                 int
	depth, colorType, compression int
	filter, interlace             int
	animated                      bool
}

var pngSignature = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}

func parsePNGHeader(data []byte) (pngHeader, error) {
	var h pngHeader
	if len(data) < 8+25 || !bytes.Equal(data[:8], pngSignature) {
		return h, errors.New("not a PNG file")
	}
	offset := 8
	sawIHDR := false
	for offset+12 <= len(data) {
		length := int(be32(data[offset : offset+4]))
		kind := string(data[offset+4 : offset+8])
		if length < 0 || length > len(data) {
			return h, errors.New("the PNG is truncated")
		}
		end := offset + 12 + length
		if end > len(data) {
			return h, errors.New("the PNG is truncated")
		}
		switch kind {
		case "IHDR":
			if sawIHDR {
				return h, errors.New("the PNG has more than one IHDR chunk")
			}
			if length != 13 {
				return h, errors.New("the PNG IHDR chunk has the wrong length")
			}
			body := data[offset+8 : offset+8+13]
			h.width, h.height = int(be32(body[0:4])), int(be32(body[4:8]))
			h.depth, h.colorType = int(body[8]), int(body[9])
			h.compression, h.filter, h.interlace = int(body[10]), int(body[11]), int(body[12])
			sawIHDR = true
		case "acTL":
			h.animated = true
		case "IEND":
			if !sawIHDR {
				return h, errors.New("the PNG has no IHDR chunk")
			}
			return h, nil
		}
		offset = end
	}
	if !sawIHDR {
		return h, errors.New("the PNG has no IHDR chunk")
	}
	return h, errors.New("the PNG has no IEND chunk")
}

func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

// validateHeroPicture enforces the head unit's format before anything is
// staged. The bytes are never re-encoded here: what the driver chose is what
// the car receives, so the previewed digest is the installed digest.
func validateHeroPicture(data []byte) (heroPicture, error) {
	var pic heroPicture
	if len(data) == 0 {
		return pic, errors.New("no picture was supplied")
	}
	if len(data) > heroMaxPicture {
		return pic, fmt.Errorf("the picture is %d bytes; the head unit accepts at most %d", len(data), heroMaxPicture)
	}
	header, err := parsePNGHeader(data)
	if err != nil {
		return pic, err
	}
	switch {
	case header.animated:
		return pic, errors.New("an animated PNG is not accepted")
	case header.width != heroWidth || header.height != heroHeight:
		return pic, fmt.Errorf("the picture is %d × %d; the head unit needs exactly %d × %d. Use Prepare picture to convert it",
			header.width, header.height, heroWidth, heroHeight)
	case header.depth != 8:
		return pic, fmt.Errorf("the picture has %d bits per channel; the head unit needs 8", header.depth)
	case header.colorType != 6:
		return pic, errors.New("the picture must be truecolour with an alpha channel (PNG colour type 6)")
	case header.compression != 0 || header.filter != 0:
		return pic, errors.New("the picture uses an unsupported PNG compression or filter method")
	case header.interlace != 0:
		return pic, errors.New("the picture is interlaced; the head unit needs a non-interlaced PNG")
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return pic, fmt.Errorf("the picture could not be decoded: %w", err)
	}
	pic.data, pic.digest = data, digest(data)
	pic.width, pic.height = header.width, header.height
	return pic, nil
}

// prepareHeroPicture converts a photograph into the format the head unit
// expects: trim the transparent margins, scale proportionally, centre on a
// transparent 378 × 243 canvas. It is the only place this feature re-encodes
// an image, and its result is handed back for the driver to save and look at
// before uploading it.
// The second result reports whether the subject was enlarged to reach the
// canvas, which the driver should know before accepting the result.
func prepareHeroPicture(data []byte) ([]byte, bool, error) {
	if len(data) == 0 {
		return nil, false, errors.New("no picture was supplied")
	}
	if len(data) > heroMaxPicture {
		return nil, false, fmt.Errorf("the picture is %d bytes; prepare accepts at most %d", len(data), heroMaxPicture)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false, fmt.Errorf("the picture could not be decoded (PNG, JPEG and GIF are accepted): %w", err)
	}
	src := toNRGBA(img)
	box := visibleBounds(src)
	if box.Empty() {
		return nil, false, errors.New("the picture has no visible content")
	}
	cropped, ok := src.SubImage(box).(*image.NRGBA)
	if !ok {
		return nil, false, errors.New("the picture could not be cropped")
	}
	subjectWidth, subjectHeight := cropped.Bounds().Dx(), cropped.Bounds().Dy()
	width, height := fitBox(subjectWidth, subjectHeight, heroWidth, heroHeight)
	if width == 0 || height == 0 {
		return nil, false, errors.New("the picture has no usable dimensions")
	}
	upscaled := width > subjectWidth || height > subjectHeight
	scaled := scaleNRGBA(normalizeNRGBA(cropped), width, height)
	canvas := image.NewNRGBA(image.Rect(0, 0, heroWidth, heroHeight))
	offsetX, offsetY := (heroWidth-width)/2, (heroHeight-height)/2
	for y := 0; y < height; y++ {
		from := y * scaled.Stride
		to := ((offsetY+y)*heroWidth + offsetX) * 4
		copy(canvas.Pix[to:to+width*4], scaled.Pix[from:from+width*4])
	}
	// The factory asset is a car on a transparent background, and Go's PNG
	// encoder writes colour type 2 for a fully opaque image — which the head
	// unit does not accept. Say so instead of producing an invalid file.
	if pictureOpaque(canvas) {
		return nil, false, errors.New("the picture has no transparent pixels. Remove the background first (any background-removal tool will do), then prepare it again: the head unit expects a car on a transparent background")
	}
	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil {
		return nil, false, err
	}
	return out.Bytes(), upscaled, nil
}

func pictureOpaque(img *image.NRGBA) bool {
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 255 {
			return false
		}
	}
	return true
}

// fitBox scales w × h to fit inside maxW × maxH, preserving the aspect ratio.
func fitBox(w, h, maxW, maxH int) (int, int) {
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	width, height := maxW, maxW*h/w
	if height > maxH {
		height, width = maxH, maxH*w/h
	}
	width, height = clampInt(width, 1, maxW), clampInt(height, 1, maxH)
	return width, height
}

func toNRGBA(img image.Image) *image.NRGBA {
	if src, ok := img.(*image.NRGBA); ok {
		return src
	}
	bounds := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			i := out.PixOffset(x-bounds.Min.X, y-bounds.Min.Y)
			if a == 0 {
				out.Pix[i+3] = 0
				continue
			}
			out.Pix[i+0] = uint8(r * 255 / a)
			out.Pix[i+1] = uint8(g * 255 / a)
			out.Pix[i+2] = uint8(b * 255 / a)
			out.Pix[i+3] = uint8(a >> 8)
		}
	}
	return out
}

// normalizeNRGBA copies a sub-image into a 0-origin image with a tight stride,
// so the scaler can index pixels by relative coordinates. A sub-image's Pix is
// already sliced to its own origin while keeping the parent's stride, so rows
// are read at y*Stride.
func normalizeNRGBA(src *image.NRGBA) *image.NRGBA {
	width, height := src.Rect.Dx(), src.Rect.Dy()
	if src.Rect.Min.X == 0 && src.Rect.Min.Y == 0 && src.Stride == width*4 {
		return src
	}
	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		from := y * src.Stride
		copy(out.Pix[y*out.Stride:(y+1)*out.Stride], src.Pix[from:from+width*4])
	}
	return out
}

// visibleBounds returns the bounding box of the pixels with a meaningful
// alpha; an image with no transparency at all is its own bounds.
func visibleBounds(src *image.NRGBA) image.Rectangle {
	found := false
	minX, minY := src.Bounds().Max.X, src.Bounds().Max.Y
	maxX, maxY := src.Bounds().Min.X, src.Bounds().Min.Y
	for y := src.Bounds().Min.Y; y < src.Bounds().Max.Y; y++ {
		for x := src.Bounds().Min.X; x < src.Bounds().Max.X; x++ {
			i := src.PixOffset(x-src.Bounds().Min.X, y-src.Bounds().Min.Y)
			if src.Pix[i+3] <= 8 {
				continue
			}
			found = true
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	if !found {
		return image.Rectangle{}
	}
	return image.Rect(minX, minY, maxX+1, maxY+1)
}

// scaleNRGBA resizes with an area average when shrinking and bilinear
// interpolation when enlarging. The standard library has no scaler and this
// feature adds no dependency.
func scaleNRGBA(src *image.NRGBA, dw, dh int) *image.NRGBA {
	src = normalizeNRGBA(src)
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	out := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	if dw <= 0 || dh <= 0 || sw <= 0 || sh <= 0 {
		return out
	}
	if sw == dw && sh == dh {
		copy(out.Pix, src.Pix)
		return out
	}
	if dw < sw || dh < sh {
		for y := 0; y < dh; y++ {
			y0, y1 := y*sh/dh, (y+1)*sh/dh
			if y1 <= y0 {
				y1 = y0 + 1
			}
			if y1 > sh {
				y1 = sh
			}
			for x := 0; x < dw; x++ {
				x0, x1 := x*sw/dw, (x+1)*sw/dw
				if x1 <= x0 {
					x1 = x0 + 1
				}
				if x1 > sw {
					x1 = sw
				}
				var sum [4]uint64
				var count uint64
				for sy := y0; sy < y1; sy++ {
					for sx := x0; sx < x1; sx++ {
						i := src.PixOffset(sx, sy)
						a := uint64(src.Pix[i+3])
						sum[0] += uint64(src.Pix[i+0]) * a
						sum[1] += uint64(src.Pix[i+1]) * a
						sum[2] += uint64(src.Pix[i+2]) * a
						sum[3] += a
						count++
					}
				}
				o := out.PixOffset(x, y)
				if count == 0 || sum[3] == 0 {
					continue
				}
				out.Pix[o+3] = uint8(sum[3] / count)
				for c := 0; c < 3; c++ {
					out.Pix[o+c] = uint8(sum[c] / sum[3])
				}
			}
		}
		return out
	}
	sample := func(x, y, c int) float64 {
		x, y = clampInt(x, 0, sw-1), clampInt(y, 0, sh-1)
		return float64(src.Pix[src.PixOffset(x, y)+c])
	}
	for y := 0; y < dh; y++ {
		fy := (float64(y)+0.5)*float64(sh)/float64(dh) - 0.5
		y0, dy := int(fy), fy-float64(int(fy))
		for x := 0; x < dw; x++ {
			fx := (float64(x)+0.5)*float64(sw)/float64(dw) - 0.5
			x0, dx := int(fx), fx-float64(int(fx))
			o := out.PixOffset(x, y)
			for c := 0; c < 4; c++ {
				top := sample(x0, y0, c)*(1-dx) + sample(x0+1, y0, c)*dx
				bottom := sample(x0, y0+1, c)*(1-dx) + sample(x0+1, y0+1, c)*dx
				out.Pix[o+c] = uint8(clampFloat(top*(1-dy)+bottom*dy, 0, 255))
			}
		}
	}
	return out
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ---- state ----

// heroStateOf classifies the observed picture state: stock, managed,
// interrupted, damaged, foreign or unknown. The stock state is proven by
// comparing the live picture with the signed repository copy, not by a
// link-count heuristic.
func heroStateOf(targets []heroTarget, ops []heroOp) string {
	if len(targets) == 0 {
		return "unknown"
	}
	managed := heroManagedOp(ops)
	anyBackup, anyLeftover, anyMissing, anySymlink, noRepo, allStock := false, false, false, false, false, true
	for _, t := range targets {
		if t.Kind == "symlink" {
			anySymlink = true
		}
		// The preserved copy and any leftover are evidence even when the live
		// path itself has gone missing: that is the interrupted state.
		if t.Backup {
			anyBackup = true
		}
		if t.Leftover {
			anyLeftover = true
		}
		if t.Kind != "file" || t.LiveDigest == "" {
			anyMissing, allStock = true, false
			continue
		}
		if !t.Repo || t.RepoDigest == "" {
			noRepo, allStock = true, false
			continue
		}
		if t.LiveDigest != t.RepoDigest {
			allStock = false
		}
	}
	switch {
	case anySymlink:
		// A symbolic link where the asset should be is somebody else's
		// modification; nothing is written over it.
		return "foreign"
	case heroManagedMatch(targets, managed):
		return "managed"
	case anyMissing && anyBackup:
		return "interrupted"
	case anyLeftover:
		return "interrupted"
	case anyBackup || managed != nil:
		return "damaged"
	case allStock:
		return "stock"
	case noRepo:
		return "unknown"
	}
	return "foreign"
}

// heroManagedOp returns the newest operation that recorded both the factory
// digests and the installed picture digest. A later operation that ended with
// the factory picture in place — a removal, a recovery, an unsupported
// verdict, or a failure, which this code only reports after proving nothing
// changed — supersedes it, so a restored unit is never classified as managed
// on the strength of an old record.
func heroManagedOp(ops []heroOp) *heroOp {
	for i := range ops { // ops are sorted newest first
		switch ops[i].State {
		case heroRemoved, heroRecovered, heroUnsupported, heroFailed:
			return nil
		}
		if len(ops[i].Originals) > 0 && ops[i].ImageDigest != "" {
			op := ops[i]
			return &op
		}
	}
	return nil
}

func heroManagedMatch(targets []heroTarget, op *heroOp) bool {
	if op == nil || len(targets) == 0 {
		return false
	}
	for _, t := range targets {
		if t.LiveDigest == "" || t.LiveDigest != op.ImageDigest {
			return false
		}
		if t.BackupDigest == "" || t.BackupDigest != op.Originals[t.Path] {
			return false
		}
	}
	return true
}

// heroMarkedUnsupported reports whether this unit already proved that a
// verified write does not appear on screen. Installation stays blocked rather
// than being retried.
func heroMarkedUnsupported(ops []heroOp) bool {
	for _, op := range ops {
		if op.State == heroUnsupported {
			return true
		}
	}
	return false
}

// heroStateHash binds a preview to the observed state.
func heroStateHash(prof heroProfile, series string, targets []heroTarget) string {
	var buffer bytes.Buffer
	fmt.Fprintf(&buffer, "firmware=%s\nseries=%s\n", prof.Firmware, series)
	for _, t := range targets {
		fmt.Fprintf(&buffer, "path=%s\nlive=%s\nbackup=%s\nrepo=%s\nleftover=%t\nkind=%s\n",
			t.Path, t.LiveDigest, t.BackupDigest, t.RepoDigest, t.Leftover, t.Kind)
	}
	return digest(buffer.Bytes())
}

type heroEval struct {
	Status   string // available, installed, incompatible, unconfirmed, conflicting, unsupported
	Reasons  []string
	Evidence []heroField
	Actions  []string // preview-install, preview-remove, preview-recover, preview-visible, preview-invisible
}

func evaluateHero(state, series string, prof heroProfile, targets []heroTarget, directoryForm []string, ops []heroOp) heroEval {
	ev := heroEval{Evidence: heroEvidence(prof, series, targets)}
	firmware := firmwareName(prof.Firmware)

	if heroMarkedUnsupported(ops) {
		ev.Status = "unsupported"
		ev.Reasons = append(ev.Reasons, "A previous picture was written to this head unit and verified by digest, but it never appeared on the My Vehicle tile: this unit resolves the hero asset from somewhere else. "+heroNextBlocked)
		return ev
	}
	if len(prof.Candidates) == 0 {
		ev.Status = "incompatible"
		ev.Reasons = append(ev.Reasons, "No hero_myvehicle asset was found under "+heroLiveRoot+": this head unit does not use the ID6 hero picture (ID5, EntryNav2 and MGU use a different layout).")
		return ev
	}
	if series == "" {
		ev.Status = "unconfirmed"
		ev.Reasons = append(ev.Reasons, fmt.Sprintf("The car's coded series is not confirmed. This unit carries hero pictures for: %s. Enter your own series and check again; it is never inferred from firmware.", strings.Join(heroSeriesList(prof), ", ")))
		return ev
	}
	if len(targets) == 0 {
		ev.Status = "unconfirmed"
		if len(directoryForm) > 0 {
			ev.Reasons = append(ev.Reasons, fmt.Sprintf("Series %s stores its hero picture as a directory (%s). That layout is not supported: reported replacements there did not take effect.", series, directoryForm[0]))
		} else {
			ev.Reasons = append(ev.Reasons, fmt.Sprintf("This head unit has no hero picture for series %s. It carries: %s.", series, strings.Join(heroSeriesList(prof), ", ")))
		}
		return ev
	}
	if len(directoryForm) > 0 {
		ev.Reasons = append(ev.Reasons, fmt.Sprintf("Ignored %d directory-form hero asset(s) for series %s; only the file form is written.", len(directoryForm), series))
	}

	switch state {
	case "stock":
		ev.Status = "available"
		if firmware == "" {
			ev.Reasons = append(ev.Reasons, "The firmware version could not be read; the picture is still writable because the state was proven by digest.")
		} else {
			ev.Reasons = append(ev.Reasons, fmt.Sprintf("Firmware %s. The live picture matches the signed repository copy, so this unit is stock.", firmware))
		}
		ev.Actions = []string{"preview-install"}
	case "managed":
		ev.Status = "installed"
		ev.Reasons = append(ev.Reasons, "A custom picture installed by this installer is in place and matches the recorded digest.")
		if latest := latestHeroOp(ops); latest != nil && latest.State == heroAwaitingVisible {
			ev.Reasons = append(ev.Reasons, "Restart iDrive while parked and look at the My Vehicle tile, then report what you see. A write that verifies but is not visible is recorded as unsupported, not as installed.")
			ev.Actions = []string{"preview-visible", "preview-invisible", "preview-remove"}
		} else {
			ev.Actions = []string{"preview-remove"}
		}
	case "interrupted":
		ev.Status = "unconfirmed"
		ev.Reasons = append(ev.Reasons, "A previous operation was interrupted: the factory picture is preserved, but the live path is missing or a temporary file was left behind.")
	case "damaged":
		ev.Status = "unconfirmed"
		ev.Reasons = append(ev.Reasons, "The managed installation does not verify: the preserved factory picture or the live picture does not match the recorded digests.")
	case "foreign":
		ev.Status = "conflicting"
		ev.Reasons = append(ev.Reasons, "The live picture differs from the signed repository copy and was not installed by this installer. Nothing is written over an unknown modification. "+heroManualRecovery)
	case "unknown":
		ev.Status = "unconfirmed"
		ev.Reasons = append(ev.Reasons, "The stock state could not be proven: the signed repository copy of the hero picture was not readable, so there is no verified state to restore from. "+heroManualRecovery)
	}
	switch state {
	case "interrupted", "damaged":
		if originals, ok := heroRecoveryEvidence(ops); ok {
			ev.Reasons = append(ev.Reasons, fmt.Sprintf("Recovery is available: a previous operation on this machine recorded the factory digest for %d path(s).", len(originals)))
			ev.Actions = []string{"preview-recover"}
		} else {
			ev.Reasons = append(ev.Reasons, "Recovery requires the digest recorded by a previous operation on this machine. "+heroManualRecovery)
		}
	}
	return ev
}

func heroEvidence(prof heroProfile, series string, targets []heroTarget) []heroField {
	field := func(name, value, state, reason string) heroField {
		return heroField{Name: name, Value: value, State: state, Reason: reason}
	}
	observed := func(name, value string) heroField {
		if value == "" {
			return field(name, "", "missing", "not observed on the head unit")
		}
		return field(name, value, "observed", "")
	}
	evidence := []heroField{
		observed("firmware", firmwareName(prof.Firmware)),
		field("hero_assets_found", fmt.Sprintf("%d", len(prof.Candidates)), "observed", ""),
	}
	if series == "" {
		return append(evidence, field("series", "", "missing",
			"the coded series cannot be established from the head-unit filesystem and is never inferred from firmware"))
	}
	evidence = append(evidence, field("series", series+" (driver-confirmed)", "observed", "confirmed independently of the head unit"))
	for _, t := range targets {
		evidence = append(evidence, observed("path", t.Path))
		evidence = append(evidence, observed("asset_tree", strings.Join([]string{t.Tree, t.Brand, t.Line}, "/")))
		evidence = append(evidence, observed("live_picture", heroSizeAndDigest(t.LiveDigest, t.LiveSize)))
		evidence = append(evidence, observed("preserved_factory", heroSizeAndDigest(t.BackupDigest, 0)))
		evidence = append(evidence, observed("repository_copy", heroSizeAndDigest(t.RepoDigest, t.RepoSize)))
	}
	return evidence
}

func heroSizeAndDigest(sum string, size int64) string {
	if sum == "" {
		return ""
	}
	if size <= 0 {
		return shortDigest(sum)
	}
	return fmt.Sprintf("%s (%d bytes)", shortDigest(sum), size)
}

func shortDigest(sum string) string {
	if len(sum) > 12 {
		return sum[:12] + "…"
	}
	return sum
}

// ---- preview binding ----

// heroPreview holds the picture bytes between preview and confirmation, so a
// confirmation can never install something other than what was previewed.
type heroPreview struct {
	action      string // install, remove, recover, visible, invisible
	series      string
	source      string // upload | factory:<path>
	imageDigest string
	picture     []byte
	paths       []string
	head        string
	fingerprint string
	stateHash   string
	createdAt   time.Time
}

var (
	heroPreviewMu sync.Mutex
	heroPreviews  = map[string]heroPreview{}
)

func storeHeroPreview(pv heroPreview) string {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return ""
	}
	id := hex.EncodeToString(token[:])
	pv.createdAt = time.Now()
	heroPreviewMu.Lock()
	defer heroPreviewMu.Unlock()
	for key, stored := range heroPreviews {
		if time.Since(stored.createdAt) > 30*time.Minute {
			delete(heroPreviews, key)
		}
	}
	heroPreviews[id] = pv
	return id
}

// takeHeroPreview removes and returns the preview; previews are single-use.
func takeHeroPreview(id string) (heroPreview, bool) {
	heroPreviewMu.Lock()
	defer heroPreviewMu.Unlock()
	pv, ok := heroPreviews[id]
	delete(heroPreviews, id)
	if ok && time.Since(pv.createdAt) > 30*time.Minute {
		return heroPreview{}, false
	}
	return pv, ok
}

// ---- journal ----

type heroStep struct {
	At     time.Time `json:"at"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Detail string    `json:"detail,omitempty"`
}

// heroOp records one operation without credentials: target identity, series,
// paths, digests and state transitions. Originals maps each live path to the
// factory digest recorded before the change, because a unit can carry the same
// series in more than one brand or line tree with different bytes.
type heroOp struct {
	ID          string            `json:"id"`
	Target      string            `json:"target"`
	Action      string            `json:"action"` // install, remove, recover, visible, invisible
	State       string            `json:"state"`
	Series      string            `json:"series,omitempty"`
	Source      string            `json:"source,omitempty"`
	Paths       []string          `json:"paths,omitempty"`
	ImageDigest string            `json:"image_digest,omitempty"`
	ImageSize   int64             `json:"image_size,omitempty"`
	Originals   map[string]string `json:"originals,omitempty"`
	Message     string            `json:"message,omitempty"`
	Next        string            `json:"next"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
	History     []heroStep        `json:"history"`
}

// heroJournalOverride points the journal at a temporary file in tests. The
// journal is separate from the 6WA one on purpose: the 6WA restart-promotion
// logic inspects the latest operation for a target and must never see these.
var heroJournalOverride string

var heroJournalMu sync.Mutex

func heroJournalFile() string {
	if heroJournalOverride != "" {
		return heroJournalOverride
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "iDriveDeck", "vehicle-image-journal.json")
}

func loadHeroOps() []heroOp {
	name := heroJournalFile()
	if name == "" {
		return nil
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil
	}
	var ops []heroOp
	if err := json.Unmarshal(data, &ops); err != nil {
		return nil
	}
	return ops
}

func saveHeroOp(op *heroOp) error {
	heroJournalMu.Lock()
	defer heroJournalMu.Unlock()
	name := heroJournalFile()
	if name == "" {
		return errors.New("no configuration directory is available to persist the operation journal")
	}
	ops := loadHeroOps()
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
	tmp, err := os.CreateTemp(filepath.Dir(name), ".vehicle-image-journal-*")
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

func targetHeroOps(ops []heroOp, target string) []heroOp {
	var out []heroOp
	for _, op := range ops {
		if op.Target == target {
			out = append(out, op)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func latestHeroOp(ops []heroOp) *heroOp {
	if len(ops) == 0 {
		return nil
	}
	op := ops[0]
	return &op
}

// heroRecoveryEvidence returns the recorded factory digests from the newest
// operation that captured them.
func heroRecoveryEvidence(ops []heroOp) (map[string]string, bool) {
	for _, op := range ops {
		if len(op.Originals) > 0 {
			return op.Originals, true
		}
	}
	return nil, false
}

func newHeroOp(target, action, series string, paths []string) heroOp {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	now := time.Now()
	return heroOp{
		ID: "hero-" + hex.EncodeToString(nonce[:]), Target: target, Action: action,
		State: heroPlanned, Series: series, Paths: paths, Next: heroNextPreview,
		CreatedAt: now, UpdatedAt: now,
	}
}

// step persists one transition before the next external effect, so an
// interruption between any two steps is recoverable from the journal.
func (op *heroOp) step(to, detail string) error {
	op.History = append(op.History, heroStep{At: time.Now(), From: op.State, To: to, Detail: detail})
	op.State = to
	op.UpdatedAt = time.Now()
	return saveHeroOp(op)
}

func (op *heroOp) fail(to, message, next string) error {
	op.Message = message
	op.Next = next
	return op.step(to, message)
}

func (op *heroOp) failErr(to, message, next string) (heroOp, error) {
	if err := op.fail(to, message, next); err != nil {
		return *op, err
	}
	return *op, errors.New(message)
}

// ---- head-unit operations ----

func heroStage(r remoteRunner, picture []byte) (string, func(), error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", nil, err
	}
	stage := heroStageRoot + "/heroimage-" + hex.EncodeToString(nonce[:])
	if _, err := r.run("umask 077; mkdir "+stage, nil, 512); err != nil {
		return "", nil, fmt.Errorf("could not create the vehicle-image staging folder: %w", err)
	}
	cleanup := func() { _, _ = r.run("rm -f "+stage+"/hero.bin; rmdir "+stage, nil, 512) }
	remote := stage + "/hero.bin"
	if _, err := r.run("umask 077; set -C; cat > "+remote, picture, 512); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("could not stage the picture: %w", err)
	}
	actual, err := r.run("cat "+remote, nil, len(picture)+1)
	if err != nil || !bytes.Equal(picture, actual) {
		cleanup()
		return "", nil, errors.New("the picture upload did not verify; nothing was changed")
	}
	return stage, cleanup, nil
}

// heroInstall preserves the factory picture, renames the new picture over the
// live path (never editing a stock file in place) and verifies every result by
// a digest read back from the head unit.
func heroInstall(r remoteRunner, target, series, source string, pic heroPicture, targets []heroTarget) (heroOp, error) {
	op := newHeroOp(target, "install", series, heroPaths(targets))
	op.Source = source
	if err := saveHeroOp(&op); err != nil {
		return op, err
	}
	// Recovery evidence before any change: the factory digest of every path.
	originals := map[string]string{}
	for _, t := range targets {
		if t.RepoDigest == "" || t.LiveDigest != t.RepoDigest {
			return op.failErr(heroFailed, "The live picture is not the verified stock factory picture, so there is no state this installer can restore. Nothing was changed. "+heroManualRecovery, heroNextManual)
		}
		originals[t.Path] = t.LiveDigest
	}
	op.Originals = originals
	op.ImageDigest, op.ImageSize = pic.digest, int64(len(pic.data))
	if err := op.step(heroBackupRecorded, "factory picture digests recorded before any change"); err != nil {
		return op, err
	}
	stage, cleanup, err := heroStage(r, pic.data)
	if err != nil {
		return op.failErr(heroFailed, err.Error(), heroNextPreview)
	}
	defer cleanup()
	if err := op.step(heroApplying, "renaming the picture over the discovered live path(s)"); err != nil {
		return op, err
	}
	output, scriptErr := r.run("/bin/sh -s", []byte(heroApplyScript(stage, targets)), 4096)
	if err := op.step(heroVerifying, "reading the installed picture back from the head unit"); err != nil {
		return op, err
	}
	problems := heroVerifyInstalled(r, targets, pic.digest, originals)
	applied := scriptErr == nil && strings.Contains(string(output), "hero_apply=done")
	if applied && len(problems) == 0 {
		op.Message = "Installed and verified by digest. Restart iDrive while parked, look at the My Vehicle tile, then report what you see: a verified write that is not visible is recorded as unsupported, not as installed."
		op.Next = heroNextLook
		return op, op.step(heroAwaitingVisible, "picture verified on disk; awaiting visual confirmation")
	}
	if len(problems) == 0 {
		problems = append(problems, firstClusterDetail(scriptErr, output))
	}
	// Uncertain outcome: re-read the observed state to tell "nothing changed"
	// from a partial write. Never decided by the exit status alone.
	if refreshed, err := heroRefreshTargets(r, series); err == nil && heroStateOf(refreshed, nil) == "stock" {
		return op.failErr(heroFailed, "The change was not applied and the head unit is still stock: "+strings.Join(problems, "; "), heroNextPreview)
	}
	return op.failErr(heroRecoveryRequired, "The installation outcome is uncertain. "+strings.Join(problems, "; "), heroNextRecover)
}

// heroRefreshTargets re-runs discovery for one series, so an uncertain outcome
// is judged against what the head unit shows now rather than against the
// snapshot taken before the write.
func heroRefreshTargets(r remoteRunner, series string) ([]heroTarget, error) {
	prof, err := collectHeroProfile(r)
	if err != nil {
		return nil, err
	}
	targets, _, err := heroTargetsFor(r, prof, series)
	return targets, err
}

func heroVerifyInstalled(r remoteRunner, targets []heroTarget, imageDigest string, originals map[string]string) []string {
	var problems []string
	for _, t := range targets {
		data, err := readHUFile(r, t.Path)
		if err != nil {
			problems = append(problems, t.Path+": "+err.Error())
			continue
		}
		if digest(data) != imageDigest {
			problems = append(problems, t.Path+": the installed picture does not match the previewed digest")
		}
		backup, err := readHUFile(r, t.Path+".orig")
		if err != nil {
			problems = append(problems, t.Path+".orig: "+err.Error())
			continue
		}
		if want := originals[t.Path]; want != "" && digest(backup) != want {
			problems = append(problems, t.Path+".orig: the preserved factory picture does not match the recorded digest")
		}
	}
	return problems
}

// heroApplyScript builds the write transaction in two phases. Phase one stages
// every copy and preserves every factory picture; phase two renames them into
// place. A failure in phase one therefore leaves no live path touched, and a
// unit with several candidates for one series is never half-written.
//
// The new picture is copied beside the destination first, so each final mv is a
// rename within one directory: a cross-filesystem mv would be copy-and-unlink
// and could leave a partial file live. The signed inode is preserved by ln and
// never edited.
//
// Installation is only permitted from the stock state, which by definition has
// no .orig and no .new beside a live path, so a failure can remove every
// sidecar and return the unit byte-for-byte to what it was.
func heroApplyScript(stage string, targets []heroTarget) string {
	sidecars := ""
	for _, t := range targets {
		sidecars += fmt.Sprintf(" %s.new %s.orig", t.Path, t.Path)
	}
	fail := func(marker string) string {
		return fmt.Sprintf(" || { rm -f%s; mount -ur /fs/sda0; echo %s; exit 1; }", sidecars, marker)
	}
	var b strings.Builder
	b.WriteString("mount -uw /fs/sda0 || { echo hero_mount=failed; exit 1; }\necho hero_mount=rw\n")
	for _, t := range targets {
		fmt.Fprintf(&b, "cp %s/hero.bin %s.new%s\n", stage, t.Path, fail("hero_copy=failed"))
		fmt.Fprintf(&b, "if test ! -e %s.orig; then ln %s %s.orig%s; fi\n", t.Path, t.Path, t.Path, fail("hero_backup=failed"))
	}
	for _, t := range targets {
		fmt.Fprintf(&b, "mv %s.new %s%s\n", t.Path, t.Path, fail("hero_rename=failed"))
	}
	b.WriteString("mount -ur /fs/sda0\necho hero_apply=done\n")
	return b.String()
}

// heroRestorePlan is one verified way back to the factory picture: either the
// preserved copy beside the live path (rung 1) or the signed repository copy
// (rung 2).
type heroRestorePlan struct {
	Path         string
	Source       string
	FromRepo     bool
	OriginalName string
}

// heroRestorePlans builds the ladder per path and refuses when neither rung
// verifies against the recorded digest.
func heroRestorePlans(targets []heroTarget, originals map[string]string) ([]heroRestorePlan, error) {
	plans := make([]heroRestorePlan, 0, len(targets))
	for _, t := range targets {
		want := originals[t.Path]
		if want == "" {
			return nil, fmt.Errorf("no factory digest was recorded for %s; recovery requires the evidence from a previous operation on this machine. %s", t.Path, heroManualRecovery)
		}
		switch {
		case t.Backup && t.BackupDigest == want:
			plans = append(plans, heroRestorePlan{Path: t.Path, Source: t.Path + ".orig", OriginalName: t.Path + ".orig"})
		case t.Repo && t.RepoDigest == want && safeHeroRepoPath(t.RepoPath):
			plans = append(plans, heroRestorePlan{Path: t.Path, Source: t.RepoPath, FromRepo: true})
		default:
			return nil, fmt.Errorf("neither the preserved copy nor the repository copy of %s matches the recorded factory digest %s; automatic recovery is refused. %s", t.Path, shortDigest(want), heroManualRecovery)
		}
	}
	if len(plans) == 0 {
		return nil, errors.New("there is nothing to restore")
	}
	return plans, nil
}

// heroRestoreScript renames the preserved copy back, or copies the signed
// repository file over the live path. Any leftover temporary file from an
// interrupted operation is removed first, so a restore cannot leave the target
// looking interrupted. The caller verifies the result by digest.
func heroRestoreScript(plans []heroRestorePlan) string {
	var b strings.Builder
	b.WriteString("mount -uw /fs/sda0 || { echo hero_mount=failed; exit 1; }\necho hero_mount=rw\n")
	for _, p := range plans {
		fmt.Fprintf(&b, "rm -f %s.new\n", p.Path)
		if p.FromRepo {
			fmt.Fprintf(&b, "cp %s %s.new || { mount -ur /fs/sda0; echo hero_copy=failed; exit 1; }\n", p.Source, p.Path)
			fmt.Fprintf(&b, "mv %s.new %s || { mount -ur /fs/sda0; echo hero_rename=failed; exit 1; }\n", p.Path, p.Path)
			continue
		}
		fmt.Fprintf(&b, "if test ! -e %s; then echo hero_backup=missing; mount -ur /fs/sda0; exit 1; fi\n", p.Source)
		fmt.Fprintf(&b, "mv %s %s || { mount -ur /fs/sda0; echo hero_rename=failed; exit 1; }\n", p.Source, p.Path)
	}
	b.WriteString("mount -ur /fs/sda0\necho hero_apply=done\n")
	return b.String()
}

// heroRemove restores the preserved factory picture and verifies it against
// the digest recorded at install time.
func heroRemove(r remoteRunner, target, series string, targets []heroTarget, ops []heroOp) (heroOp, error) {
	op := newHeroOp(target, "remove", series, heroPaths(targets))
	if err := saveHeroOp(&op); err != nil {
		return op, err
	}
	recorded, _ := heroRecoveryEvidence(ops)
	originals := map[string]string{}
	for _, t := range targets {
		if !t.Backup || t.BackupDigest == "" {
			return op.failErr(heroFailed, "The preserved factory picture is missing for "+t.Path+"; removal is blocked. "+heroManualRecovery, heroNextManual)
		}
		if want, ok := recorded[t.Path]; ok && want != t.BackupDigest {
			return op.failErr(heroFailed, "The preserved factory picture does not match the digest recorded at install time; removal is blocked for manual investigation. "+heroManualRecovery, heroNextManual)
		}
		originals[t.Path] = t.BackupDigest
	}
	op.Originals = originals
	if err := op.step(heroBackupRecorded, "preserved factory picture verified before removal"); err != nil {
		return op, err
	}
	plans := make([]heroRestorePlan, 0, len(targets))
	for _, t := range targets {
		plans = append(plans, heroRestorePlan{Path: t.Path, Source: t.Path + ".orig"})
	}
	if err := op.step(heroApplying, "renaming the preserved factory picture back"); err != nil {
		return op, err
	}
	output, scriptErr := r.run("/bin/sh -s", []byte(heroRestoreScript(plans)), 4096)
	if err := op.step(heroVerifying, "reading the restored picture back from the head unit"); err != nil {
		return op, err
	}
	problems := heroVerifyRestored(r, targets, originals)
	if scriptErr == nil && len(problems) == 0 && strings.Contains(string(output), "hero_apply=done") {
		op.Message = "Removed and verified: the factory picture is back in place. Restart iDrive while parked to see it."
		op.Next = heroNextNone
		return op, op.step(heroRemoved, "factory picture restored and verified")
	}
	if len(problems) == 0 {
		problems = append(problems, firstClusterDetail(scriptErr, output))
	}
	return op.failErr(heroRecoveryRequired, "The removal outcome is uncertain. "+strings.Join(problems, "; "), heroNextRecover)
}

func heroVerifyRestored(r remoteRunner, targets []heroTarget, originals map[string]string) []string {
	var problems []string
	for _, t := range targets {
		want := originals[t.Path]
		if want == "" {
			problems = append(problems, t.Path+": no recorded factory digest to verify against")
			continue
		}
		data, err := readHUFile(r, t.Path)
		if err != nil {
			problems = append(problems, t.Path+": "+err.Error())
			continue
		}
		if digest(data) != want {
			problems = append(problems, t.Path+": the restored picture does not match the recorded factory digest")
		}
	}
	return problems
}

// heroRecover walks the recovery ladder: the preserved copy first, then the
// signed repository copy, and manual evidence when neither verifies.
func heroRecover(r remoteRunner, target, series string, targets []heroTarget, ops []heroOp) (heroOp, error) {
	recorded, ok := heroRecoveryEvidence(ops)
	if !ok {
		return heroOp{}, errors.New("recovery requires the digest recorded by a previous operation on this machine. " + heroManualRecovery)
	}
	op := newHeroOp(target, "recover", series, heroPaths(targets))
	op.Originals = recorded
	if err := saveHeroOp(&op); err != nil {
		return op, err
	}
	plans, err := heroRestorePlans(targets, recorded)
	if err != nil {
		return op.failErr(heroRecoveryRequired, err.Error(), heroNextManual)
	}
	if err := op.step(heroBackupRecorded, "recovery source verified against the recorded factory digests"); err != nil {
		return op, err
	}
	detail := "restoring the preserved factory picture"
	for _, p := range plans {
		if p.FromRepo {
			detail = "restoring the factory picture from the signed repository copy"
			break
		}
	}
	if err := op.step(heroApplying, detail); err != nil {
		return op, err
	}
	output, scriptErr := r.run("/bin/sh -s", []byte(heroRestoreScript(plans)), 4096)
	if err := op.step(heroVerifying, "reading the restored picture back from the head unit"); err != nil {
		return op, err
	}
	problems := heroVerifyRestored(r, targets, recorded)
	if scriptErr == nil && len(problems) == 0 && strings.Contains(string(output), "hero_apply=done") {
		op.Message = "Recovered and verified: the factory picture is back in place (" + detail + ")."
		op.Next = heroNextNone
		return op, op.step(heroRecovered, "target returned to the verified factory state")
	}
	if len(problems) == 0 {
		problems = append(problems, firstClusterDetail(scriptErr, output))
	}
	return op.failErr(heroRecoveryRequired, "The recovery outcome is uncertain. "+strings.Join(problems, "; ")+". "+heroManualRecovery, heroNextManual)
}

// heroAttest records what the driver actually saw. "visible" completes the
// installation; "invisible" reverts it and blocks further installation on this
// unit, because a verified write that does not appear means the HMI resolves
// the asset somewhere else.
func heroAttest(r remoteRunner, target, series string, targets []heroTarget, ops []heroOp, visible bool) (heroOp, error) {
	action := "visible"
	if !visible {
		action = "invisible"
	}
	op := newHeroOp(target, action, series, heroPaths(targets))
	originals, _ := heroRecoveryEvidence(ops)
	if managed := heroManagedOp(ops); managed != nil {
		op.ImageDigest = managed.ImageDigest
	}
	op.Originals = originals
	if err := saveHeroOp(&op); err != nil {
		return op, err
	}
	if op.ImageDigest == "" || len(originals) == 0 {
		return op.failErr(heroRecoveryRequired, "There is no recorded installation evidence on this machine to act on. "+heroManualRecovery, heroNextManual)
	}
	if visible {
		if problems := heroVerifyInstalled(r, targets, op.ImageDigest, originals); len(problems) > 0 {
			return op.failErr(heroRecoveryRequired, "The picture on the head unit no longer verifies: "+strings.Join(problems, "; "), heroNextRecover)
		}
		op.Message = "Installed and confirmed on screen. The factory picture is preserved on the head unit; Remove restores it."
		op.Next = heroNextNone
		return op, op.step(heroInstalled, "driver confirmed the picture is visible on the My Vehicle tile")
	}
	if err := op.step(heroApplying, "driver reported the picture did not appear; reverting"); err != nil {
		return op, err
	}
	plans, err := heroRestorePlans(targets, originals)
	if err != nil {
		return op.failErr(heroRecoveryRequired, err.Error(), heroNextManual)
	}
	output, scriptErr := r.run("/bin/sh -s", []byte(heroRestoreScript(plans)), 4096)
	problems := heroVerifyRestored(r, targets, originals)
	if len(problems) == 0 && scriptErr != nil {
		problems = append(problems, firstClusterDetail(scriptErr, output))
	}
	if len(problems) > 0 {
		return op.failErr(heroRecoveryRequired, "The picture did not appear and the revert is uncertain. "+strings.Join(problems, "; "), heroNextRecover)
	}
	op.Message = "The picture was written and verified but never appeared, so this head unit resolves the hero asset from somewhere else. The factory picture was restored and installation stays blocked on this unit."
	op.Next = heroNextBlocked
	return op, op.step(heroUnsupported, "factory picture restored; a verified write had no visible effect")
}

func heroPaths(targets []heroTarget) []string {
	paths := make([]string, 0, len(targets))
	for _, t := range targets {
		paths = append(paths, t.Path)
	}
	return paths
}

// ---- request handling ----

// performHeroRequest handles the four vehicle-image actions. "prepare" is
// local-only and never contacts the head unit.
func performHeroRequest(in request) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	if in.EntryNav {
		return fail(errors.New("The vehicle image option requires an NBT Evo head unit with the ID6 interface."))
	}
	switch in.Hero {
	case "prepare":
		return heroPrepareOutcome(in)
	case "check":
	case "preview":
		switch in.HeroOp {
		case "install", "remove", "recover", "visible", "invisible":
		default:
			return fail(errors.New("Choose one vehicle image operation at a time."))
		}
	case "confirm":
		if in.HeroToken == "" {
			return fail(errors.New("The confirmation is not bound to a preview. Check the status and preview the operation again."))
		}
	default:
		return fail(errors.New("Unknown vehicle image operation."))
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
	return performHero(in, runner, target.Head)
}

// heroPrepareOutcome converts a photograph into the head unit's format and
// returns it for the browser to save, so the driver can look at the result
// before uploading it. It touches no car.
func heroPrepareOutcome(in request) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	raw, err := base64.StdEncoding.DecodeString(in.HeroImage)
	if err != nil || len(raw) == 0 {
		return fail(errors.New("The picture could not be read. Choose an image file and try again."))
	}
	prepared, upscaled, err := prepareHeroPicture(raw)
	if err != nil {
		return fail(err)
	}
	pic, err := validateHeroPicture(prepared)
	if err != nil {
		return fail(fmt.Errorf("the prepared picture failed validation: %w", err))
	}
	message := fmt.Sprintf("Prepared a %d × %d RGBA PNG, %d bytes, SHA-256 %s.\n", pic.width, pic.height, len(prepared), pic.digest)
	if upscaled {
		message += "The subject was smaller than the canvas and was enlarged, so it may look soft; a larger photograph gives a sharper result.\n"
	}
	message += "Your browser saved it as nbt-hero.png: open it to check the framing, then choose it as the picture and preview the installation."
	return outcome{State: "prepared", Data: base64.StdEncoding.EncodeToString(prepared), Message: message}
}

func performHero(in request, r remoteRunner, head string) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	series := strings.ToUpper(strings.TrimSpace(in.HeroSeries))
	target := head + " " + in.Fingerprint
	prof, err := collectHeroProfile(r)
	if err != nil {
		return fail(fmt.Errorf("could not read the vehicle image state from the head unit: %w", err))
	}
	var targets []heroTarget
	var directoryForm []string
	if series != "" {
		if targets, directoryForm, err = heroTargetsFor(r, prof, series); err != nil {
			return fail(err)
		}
	}
	ops := targetHeroOps(loadHeroOps(), target)
	state := "unknown"
	if series != "" {
		state = heroStateOf(targets, ops)
	}
	switch in.Hero {
	case "check":
		ev := evaluateHero(state, series, prof, targets, directoryForm, ops)
		return outcome{State: "checked", Message: heroSummary(head, state, ev), Actions: ev.Actions}
	case "preview":
		return heroPreviewOutcome(in, r, head, target, series, state, prof, targets, directoryForm, ops)
	case "confirm":
		return heroConfirmOutcome(in, r, head, target, series, state, prof, targets, directoryForm, ops)
	}
	return fail(errors.New("Unknown vehicle image operation."))
}

func heroSummary(head, state string, ev heroEval) string {
	var out bytes.Buffer
	fmt.Fprintf(&out, "Custom vehicle image: %s\n", strings.ToUpper(ev.Status))
	fmt.Fprintf(&out, "Target: %s\n", head)
	out.WriteString("Replace the picture on the My Vehicle tile with your own car, or with another factory picture this head unit already carries. The factory picture is preserved and restored by Remove.\n")
	if state != "" {
		fmt.Fprintf(&out, "Picture state: %s\n", state)
	}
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

// heroSource resolves the picture bytes for an install preview: either the
// uploaded picture, or a factory hero already on this head unit.
func heroSource(in request, r remoteRunner, prof heroProfile, series string) (heroPicture, string, error) {
	switch in.HeroSource {
	case "", "upload":
		raw, err := base64.StdEncoding.DecodeString(in.HeroImage)
		if err != nil || len(raw) == 0 {
			return heroPicture{}, "", errors.New("choose a picture file first")
		}
		picture, err := validateHeroPicture(raw)
		if err != nil {
			return heroPicture{}, "", err
		}
		return picture, "upload", nil
	case "factory":
		from := strings.ToUpper(strings.TrimSpace(in.HeroFrom))
		if from == "" {
			return heroPicture{}, "", errors.New("choose which factory picture to use (a series this head unit already carries)")
		}
		if from == series {
			return heroPicture{}, "", errors.New("that is the picture already in place for this series; there is nothing to change")
		}
		for _, c := range prof.Candidates {
			if c.Series != from || c.Form != "file" || c.Kind != "file" || !safeHeroPath(c.Path) {
				continue
			}
			data, err := readHUFile(r, c.Path)
			if err != nil {
				return heroPicture{}, "", err
			}
			picture, err := validateHeroPicture(data)
			if err != nil {
				return heroPicture{}, "", fmt.Errorf("the factory picture for %s cannot be used: %w", from, err)
			}
			return picture, "factory:" + c.Path, nil
		}
		return heroPicture{}, "", fmt.Errorf("this head unit has no file-form hero picture for series %s", from)
	}
	return heroPicture{}, "", errors.New("unknown picture source")
}

func heroPreviewOutcome(in request, r remoteRunner, head, target, series, state string, prof heroProfile, targets []heroTarget, directoryForm []string, ops []heroOp) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	ev := evaluateHero(state, series, prof, targets, directoryForm, ops)
	var picture heroPicture
	var source string
	switch in.HeroOp {
	case "install":
		if state != "stock" || ev.Status != "available" {
			return fail(fmt.Errorf("installation is not permitted: the observed state is %q (%s). %s", state, ev.Status, strings.Join(ev.Reasons, " ")))
		}
		pic, from, err := heroSource(in, r, prof, series)
		if err != nil {
			return fail(err)
		}
		picture, source = pic, from
		for _, t := range targets {
			if t.LiveDigest == picture.digest {
				return fail(errors.New("that picture is already in place; there is nothing to change"))
			}
		}
	case "remove":
		if state != "managed" {
			return fail(fmt.Errorf("removal is permitted only for a picture this installer placed and verified; the observed state is %q", state))
		}
	case "recover":
		if state != "interrupted" && state != "damaged" {
			return fail(fmt.Errorf("recovery is offered only after an interrupted or damaged operation; the observed state is %q", state))
		}
		if _, ok := heroRecoveryEvidence(ops); !ok {
			return fail(errors.New("recovery requires the digest recorded by a previous operation on this machine. " + heroManualRecovery))
		}
	case "visible", "invisible":
		if state != "managed" {
			return fail(fmt.Errorf("that report applies only to a picture this installer placed; the observed state is %q", state))
		}
		if latest := latestHeroOp(ops); latest == nil || latest.State != heroAwaitingVisible {
			return fail(errors.New("there is no installation awaiting your report"))
		}
	default:
		return fail(errors.New("Choose one vehicle image operation at a time."))
	}
	token := storeHeroPreview(heroPreview{
		action: in.HeroOp, series: series, source: source, imageDigest: picture.digest,
		picture: picture.data, paths: heroPaths(targets), head: head,
		fingerprint: in.Fingerprint, stateHash: heroStateHash(prof, series, targets),
	})
	if token == "" {
		return fail(errors.New("could not bind the preview; try again"))
	}
	return outcome{State: "preview", Token: token, Message: heroPreviewText(in.HeroOp, head, series, state, targets, picture, source, ev)}
}

func heroPreviewText(action, head, series, state string, targets []heroTarget, pic heroPicture, source string, ev heroEval) string {
	var out bytes.Buffer
	fmt.Fprintf(&out, "Preview — %s vehicle image\n", action)
	fmt.Fprintf(&out, "Target: %s (SSH fingerprint confirmed)\n", head)
	if series != "" {
		fmt.Fprintf(&out, "Series: %s (driver-confirmed)\n", series)
	}
	fmt.Fprintf(&out, "Observed state: %s\n", state)
	for _, reason := range ev.Reasons {
		fmt.Fprintf(&out, "- %s\n", reason)
	}
	listPaths := func() {
		for _, t := range targets {
			fmt.Fprintf(&out, "- %s\n", t.Path)
		}
	}
	switch action {
	case "install":
		if pic.data != nil {
			fmt.Fprintf(&out, "Picture: %d × %d, %d bytes, SHA-256 %s\n", pic.width, pic.height, len(pic.data), pic.digest)
		}
		if strings.HasPrefix(source, "factory:") {
			fmt.Fprintf(&out, "Source: the factory picture at %s on this head unit\n", strings.TrimPrefix(source, "factory:"))
		} else {
			out.WriteString("Source: the picture you chose on this computer\n")
		}
		out.WriteString("Changes: for each path below, the factory picture is preserved as <path>.orig (a link to the signed inode, never edited in place) and the new picture is renamed over the live path.\n")
		listPaths()
		out.WriteString("Restart: restart iDrive while parked, then report whether the picture appears. A write that verifies but is not visible is recorded as unsupported and reverted.\n")
	case "remove":
		out.WriteString("Changes: rename the preserved factory picture back over the live path and verify it against the digest recorded at install time.\n")
		listPaths()
	case "recover":
		out.WriteString("Changes: restore the factory picture from the preserved copy, or from the signed repository copy when the preserved copy is missing, and verify it against the recorded digest.\n")
		listPaths()
	case "visible":
		out.WriteString("Changes: none on the head unit. Records that the picture is visible and completes the installation after re-verifying the digest.\n")
	case "invisible":
		out.WriteString("Changes: restore the factory picture and record this head unit as unsupported, because a verified write did not appear. Installation stays blocked here.\n")
	}
	out.WriteString("The confirmation is bound to this target, the observed state and this exact picture digest; any change invalidates it.")
	return out.String()
}

func heroConfirmOutcome(in request, r remoteRunner, head, target, series, state string, prof heroProfile, targets []heroTarget, directoryForm []string, ops []heroOp) outcome {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	pv, ok := takeHeroPreview(in.HeroToken)
	if !ok {
		return fail(errors.New("This confirmation is no longer bound to a preview; it was already used, expired, or the installer restarted. Check the status and preview again."))
	}
	if pv.head != head || pv.fingerprint != in.Fingerprint {
		return fail(errors.New("The confirmation is bound to a different head unit. Check the status and preview again."))
	}
	if pv.series != series {
		return fail(errors.New("The confirmed series changed since the preview; the preview was invalidated. Check the status and preview again."))
	}
	if heroStateHash(prof, series, targets) != pv.stateHash {
		return fail(errors.New("The head-unit state changed since the preview; the preview was invalidated. Check the status and preview the operation again."))
	}
	var (
		op  heroOp
		err error
	)
	switch pv.action {
	case "install":
		if state == "managed" {
			return outcome{State: "installed", Message: "A custom picture is already installed and verified on this target."}
		}
		// The confirmed bytes are the previewed bytes: never re-read from the
		// request, and never install a picture whose digest moved.
		pic, picErr := validateHeroPicture(pv.picture)
		if picErr != nil {
			return fail(picErr)
		}
		if pic.digest != pv.imageDigest {
			return fail(errors.New("The previewed picture changed inside the installer; preview the operation again."))
		}
		op, err = heroInstall(r, target, series, pv.source, pic, targets)
	case "remove":
		op, err = heroRemove(r, target, series, targets, ops)
	case "recover":
		op, err = heroRecover(r, target, series, targets, ops)
	case "visible":
		op, err = heroAttest(r, target, series, targets, ops, true)
	case "invisible":
		op, err = heroAttest(r, target, series, targets, ops, false)
	default:
		return fail(errors.New("The preview is bound to an unknown operation."))
	}
	message := op.Message
	if message == "" && err != nil {
		message = err.Error()
	}
	if message == "" {
		message = "The operation completed."
	}
	return outcome{State: op.State, Message: message}
}
