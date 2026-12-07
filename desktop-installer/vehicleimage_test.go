package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// ---- test pictures ----

// heroPNG builds a spec-compliant picture: 378 × 243, 8-bit truecolour with
// alpha, non-interlaced. The seed varies the content so two pictures never
// share a digest.
func heroPNG(t *testing.T, seed string) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, heroWidth, heroHeight))
	var hash uint32 = 2166136261
	for i := 0; i < len(seed); i++ {
		hash = (hash ^ uint32(seed[i])) * 16777619
	}
	tone := byte(hash>>8) | 1
	shift := int(hash % 20)
	for y := 0; y < heroHeight; y++ {
		for x := 0; x < heroWidth; x++ {
			i := img.PixOffset(x, y)
			if x > 60+shift && x < 320+shift && y > 70 && y < 190 {
				img.Pix[i+0], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = tone, 40, byte(90+shift), 255
			}
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatal(err)
	}
	data := buffer.Bytes()
	if header, err := parsePNGHeader(data); err != nil || header.colorType != 6 {
		t.Fatalf("the test picture is not the shape the tests assume: %v %+v", err, header)
	}
	return data
}

// patchIHDR mutates the IHDR payload and repairs the chunk checksum, so the
// decoder still reads the file and the header check sees the mutation.
func patchIHDR(t *testing.T, data []byte, mutate func(header []byte)) []byte {
	t.Helper()
	out := append([]byte(nil), data...)
	mutate(out[16:29])
	binary.BigEndian.PutUint32(out[29:33], crc32.ChecksumIEEE(out[12:29]))
	return out
}

// insertChunk adds a chunk after IHDR.
func insertChunk(t *testing.T, data []byte, kind string, payload []byte) []byte {
	t.Helper()
	chunk := make([]byte, 0, 12+len(payload))
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(payload)))
	chunk = append(chunk, length[:]...)
	chunk = append(chunk, kind...)
	chunk = append(chunk, payload...)
	sum := crc32.ChecksumIEEE(append([]byte(kind), payload...))
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], sum)
	chunk = append(chunk, crc[:]...)
	return append(append(append([]byte(nil), data[:33]...), chunk...), data[33:]...)
}

// ---- fake head unit ----

const (
	heroTestLiveDir = heroLiveRoot + "/ID5/data/ro/bmw/id6l/assetDB/Domains/Main/Heroes/"
	heroTestRepoDir = heroRepoRoot + "/ID5/data/ro/bmw/id6l/assetDB/Domains/Main/Heroes/"
	heroTestMLive   = heroLiveRoot + "/ID5/data/ro/bmwm/id6l/assetDB/Domains/Main/Heroes/"
)

type heroHU struct {
	firmware       string
	files          map[string][]byte
	dirs           map[string]bool
	writable       bool
	failMount      bool
	failCopy       bool
	failRename     bool
	failStaging    bool
	corruptStaging bool
	failCopyPath   string // only a copy to this destination fails
	dropOnRename   bool   // the session dies at the rename, so no guard runs
	sizeBias       int    // reported hero_size is off by this many bytes
	offline        bool
	log            []string
}

func stockHeroHU(t *testing.T, series ...string) *heroHU {
	t.Helper()
	h := &heroHU{firmware: "NBTevo_Y24073J", files: map[string][]byte{}, dirs: map[string]bool{}}
	for _, name := range series {
		factory := heroPNG(t, "factory-"+name)
		dir := heroTestLiveDir
		if strings.HasPrefix(name, "F9") {
			dir = heroTestMLive
		}
		h.files[dir+"hero_myvehicle_"+name] = factory
		h.files[strings.Replace(dir, heroLiveRoot, heroRepoRoot, 1)+"hero_myvehicle_"+name] = bytes.Clone(factory)
	}
	return h
}

func useHeroTestJournal(t *testing.T) {
	t.Helper()
	heroJournalOverride = filepath.Join(t.TempDir(), "vehicle-image-journal.json")
	t.Cleanup(func() { heroJournalOverride = "" })
	heroPreviewMu.Lock()
	heroPreviews = map[string]heroPreview{}
	heroPreviewMu.Unlock()
}

var heroGuardEcho = regexp.MustCompile(`echo ([A-Za-z0-9_=]+)`)

var heroGuardRM = regexp.MustCompile(`rm -f ([^;]+)`)

func (h *heroHU) run(cmd string, input []byte, _ int) ([]byte, error) {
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
		return h.apply(script)
	case strings.HasPrefix(cmd, "cat "):
		name := strings.TrimPrefix(cmd, "cat ")
		data, ok := h.files[name]
		if !ok || len(data) == 0 {
			return nil, fmt.Errorf("cat: %s: No such file or directory", name)
		}
		return bytes.Clone(data), nil
	case strings.HasPrefix(cmd, "umask 077; mkdir "):
		h.dirs[strings.TrimPrefix(cmd, "umask 077; mkdir ")] = true
		return nil, nil
	case strings.HasPrefix(cmd, "umask 077; set -C; cat > "):
		name := strings.TrimPrefix(cmd, "umask 077; set -C; cat > ")
		if h.failStaging {
			return nil, errors.New("no space left on device")
		}
		staged := bytes.Clone(input)
		if h.corruptStaging && len(staged) > 0 {
			staged[0] ^= 0xff
		}
		h.files[name] = staged
		return nil, nil
	case strings.HasPrefix(cmd, "rm -f "):
		for _, part := range strings.Split(cmd, ";") {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(part, "rm -f ") {
				delete(h.files, strings.TrimPrefix(part, "rm -f "))
			}
		}
		return nil, nil
	}
	return nil, nil
}

var (
	heroReIfLn = regexp.MustCompile(`^if test ! -e (\S+); then ln (\S+) (\S+)`)
	heroReCp   = regexp.MustCompile(`^cp (\S+) (\S+)`)
	heroReLn   = regexp.MustCompile(`^ln (\S+) (\S+)`)
	heroReMv   = regexp.MustCompile(`^mv (\S+) (\S+)`)
	heroReEcho = regexp.MustCompile(`^echo (\S+)$`)
)

// apply interprets the restricted command set the generated scripts use, so
// the tests exercise the real script text rather than a stub.
func (h *heroHU) apply(script string) ([]byte, error) {
	var out bytes.Buffer
	for _, raw := range strings.Split(script, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		guard := ""
		if i := strings.Index(line, "|| {"); i >= 0 {
			guard, line = line[i:], strings.TrimSpace(line[:i])
		}
		failed := func() ([]byte, error) {
			// The generated guards clean up their own sidecars and restore the
			// mount before exiting; the fake has to do the same, or a rollback
			// would pass the tests without really being tested.
			if m := heroGuardRM.FindStringSubmatch(guard); m != nil {
				for _, name := range strings.Fields(m[1]) {
					delete(h.files, name)
				}
			}
			if strings.Contains(guard, "mount -ur") {
				h.writable = false
			}
			if m := heroGuardEcho.FindStringSubmatch(guard); m != nil {
				out.WriteString(m[1] + "\n")
			}
			return out.Bytes(), errors.New("exit 1")
		}
		switch {
		case strings.HasPrefix(line, "mount -uw /fs/sda0"):
			if h.failMount {
				return failed()
			}
			h.writable = true
		case strings.HasPrefix(line, "mount -ur /fs/sda0"):
			h.writable = false
		case heroReEcho.MatchString(line):
			out.WriteString(heroReEcho.FindStringSubmatch(line)[1] + "\n")
		default:
			if !h.writable {
				return nil, errors.New("read-only file system")
			}
			switch {
			case heroReIfLn.MatchString(line):
				m := heroReIfLn.FindStringSubmatch(line)
				if _, exists := h.files[m[1]]; !exists {
					if h.failCopy {
						return failed()
					}
					h.files[m[3]] = bytes.Clone(h.files[m[2]])
				}
			case heroReCp.MatchString(line):
				m := heroReCp.FindStringSubmatch(line)
				source, ok := h.files[m[1]]
				if !ok || h.failCopy || m[2] == h.failCopyPath {
					return failed()
				}
				h.files[m[2]] = bytes.Clone(source)
			case heroReLn.MatchString(line):
				m := heroReLn.FindStringSubmatch(line)
				source, ok := h.files[m[1]]
				if !ok {
					return failed()
				}
				h.files[m[2]] = bytes.Clone(source)
			case strings.HasPrefix(line, "rm -f "):
				delete(h.files, strings.TrimPrefix(line, "rm -f "))
			case heroReMv.MatchString(line):
				if h.dropOnRename {
					return nil, errors.New("connection lost")
				}
				m := heroReMv.FindStringSubmatch(line)
				source, ok := h.files[m[1]]
				if !ok || h.failRename {
					return failed()
				}
				h.files[m[2]] = source
				delete(h.files, m[1])
			}
		}
	}
	return out.Bytes(), nil
}

func (h *heroHU) profile() string {
	var out bytes.Buffer
	fmt.Fprintf(&out, "firmware=%s\n", h.firmware)
	var paths []string
	for p := range h.files {
		base := path.Base(p)
		if !strings.HasPrefix(p, heroLiveRoot+"/") {
			continue // the repository tree is not part of the live asset search
		}
		if !h.isHeroName(base) {
			continue // find matches the hero names, including their siblings
		}
		paths = append(paths, p)
	}
	for p := range h.dirs {
		if h.isHeroName(path.Base(p)) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		fmt.Fprintf(&out, "hero_path=%s\n", p)
		switch data, ok := h.files[p]; {
		case h.dirs[p]:
			out.WriteString("hero_kind=dir\n")
		case !ok:
			out.WriteString("hero_kind=missing\n")
		default:
			fmt.Fprintf(&out, "hero_kind=file\nhero_size=%d\n", len(data)+h.sizeBias)
		}
		if backup, ok := h.files[p+".orig"]; ok {
			fmt.Fprintf(&out, "hero_backup=present\nhero_backup_size=%d\n", len(backup))
		} else {
			out.WriteString("hero_backup=absent\n")
		}
		if _, ok := h.files[p+".new"]; ok {
			out.WriteString("hero_new=present\n")
		} else {
			out.WriteString("hero_new=absent\n")
		}
		repo := strings.Replace(p, heroLiveRoot, heroRepoRoot, 1)
		fmt.Fprintf(&out, "hero_repo_path=%s\n", repo)
		if data, ok := h.files[repo]; ok {
			fmt.Fprintf(&out, "hero_repo=present\nhero_repo_size=%d\n", len(data))
		} else {
			out.WriteString("hero_repo=absent\n")
		}
	}
	out.WriteString("profile=done\n")
	return out.String()
}

func (h *heroHU) isHeroName(base string) bool {
	return strings.HasPrefix(base, "hero_myvehicle_") || strings.HasPrefix(strings.ToLower(base), "id6hero")
}

// heroState runs the real discovery path against the fake unit.
func heroState(t *testing.T, h *heroHU, series string, ops []heroOp) (heroProfile, []heroTarget, string) {
	t.Helper()
	prof, err := collectHeroProfile(h)
	if err != nil {
		t.Fatal(err)
	}
	targets, directoryForm, err := heroTargetsFor(h, prof, series)
	if err != nil {
		t.Fatal(err)
	}
	if len(directoryForm) > 0 {
		t.Fatalf("unexpected directory-form assets: %v", directoryForm)
	}
	return prof, targets, heroStateOf(targets, ops)
}

func heroRequestFor(action, op, series, source string, picture []byte) request {
	return request{Hero: action, HeroOp: op, HeroSeries: series, HeroSource: source,
		HeroImage: base64.StdEncoding.EncodeToString(picture), Fingerprint: "SHA256:fp"}
}

// ---- picture validation ----

func TestHeroPictureValidation(t *testing.T) {
	good := heroPNG(t, "good")
	if _, err := validateHeroPicture(good); err != nil {
		t.Fatalf("a compliant picture was rejected: %v", err)
	}
	tooBig := make([]byte, heroMaxPicture+1)
	copy(tooBig, good)
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"empty", nil, "no picture"},
		{"not a png", []byte("GIF89a and then some padding to be long enough"), "not a PNG"},
		{"oversized", tooBig, "at most"},
		{"truncated", good[:len(good)-40], "truncated"},
		{"wrong width", patchIHDR(t, good, func(h []byte) { binary.BigEndian.PutUint32(h[0:4], 377) }), "378"},
		{"wrong height", patchIHDR(t, good, func(h []byte) { binary.BigEndian.PutUint32(h[4:8], 244) }), "243"},
		{"sixteen bit", patchIHDR(t, good, func(h []byte) { h[8] = 16 }), "8"},
		{"no alpha", patchIHDR(t, good, func(h []byte) { h[9] = 2 }), "colour type 6"},
		{"interlaced", patchIHDR(t, good, func(h []byte) { h[12] = 1 }), "interlaced"},
		{"bad compression", patchIHDR(t, good, func(h []byte) { h[10] = 1 }), "compression"},
		{"bad filter", patchIHDR(t, good, func(h []byte) { h[11] = 1 }), "filter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateHeroPicture(tc.data)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	t.Run("animated", func(t *testing.T) {
		animated := insertChunk(t, good, "acTL", []byte{0, 0, 0, 2, 0, 0, 0, 0})
		if _, err := validateHeroPicture(animated); err == nil || !strings.Contains(err.Error(), "animated") {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("the decoder cannot enforce the spec alone", func(t *testing.T) {
		// image/png accepts an interlaced header, which is why the IHDR is
		// parsed directly.
		interlaced := patchIHDR(t, good, func(h []byte) { h[12] = 1 })
		if _, err := png.DecodeConfig(bytes.NewReader(interlaced)); err != nil {
			t.Skipf("the standard library now rejects interlaced headers: %v", err)
		}
		if _, err := validateHeroPicture(interlaced); err == nil {
			t.Fatal("the interlaced picture was accepted")
		}
	})
}

func TestPrepareHeroPicture(t *testing.T) {
	// A large photograph with a transparent margin all round.
	src := image.NewNRGBA(image.Rect(0, 0, 1200, 800))
	for y := 200; y < 600; y++ {
		for x := 300; x < 900; x++ {
			i := src.PixOffset(x, y)
			src.Pix[i+0], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = 20, 120, 200, 255
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, src); err != nil {
		t.Fatal(err)
	}
	prepared, upscaled, err := prepareHeroPicture(buffer.Bytes())
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if upscaled {
		t.Fatal("a 600 × 400 subject fitted into 378 × 243 must not be reported as enlarged")
	}
	pic, err := validateHeroPicture(prepared)
	if err != nil {
		t.Fatalf("the prepared picture does not satisfy the head unit: %v", err)
	}
	if pic.width != heroWidth || pic.height != heroHeight {
		t.Fatalf("prepared size = %d × %d", pic.width, pic.height)
	}
	img, err := png.Decode(bytes.NewReader(prepared))
	if err != nil {
		t.Fatal(err)
	}
	// The 3:2 subject is fitted to the canvas and centred: the corners stay
	// transparent and the middle is the subject.
	if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
		t.Fatal("the prepared picture is not centred on a transparent canvas")
	}
	if _, _, _, a := img.At(heroWidth/2, heroHeight/2).RGBA(); a == 0 {
		t.Fatal("the subject did not survive the preparation")
	}
	again, _, err := prepareHeroPicture(buffer.Bytes())
	if err != nil || !bytes.Equal(prepared, again) {
		t.Fatal("preparation is not deterministic")
	}

	t.Run("an opaque picture that fills the canvas is refused with guidance", func(t *testing.T) {
		// 756 × 486 is the canvas aspect ratio, so the fitted picture covers
		// every pixel and Go's encoder would write colour type 2.
		photo := image.NewRGBA(image.Rect(0, 0, 756, 486))
		for y := 0; y < 486; y++ {
			for x := 0; x < 756; x++ {
				photo.Set(x, y, color.RGBA{R: uint8(x / 3), G: uint8(y / 2), B: 90, A: 255})
			}
		}
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, photo); err != nil {
			t.Fatal(err)
		}
		_, _, err := prepareHeroPicture(encoded.Bytes())
		if err == nil || !strings.Contains(err.Error(), "transparent") {
			t.Fatalf("an opaque picture should be refused with guidance, got %v", err)
		}
	})
	t.Run("an opaque photograph keeps transparent margins", func(t *testing.T) {
		photo := image.NewRGBA(image.Rect(0, 0, 640, 640))
		for y := 0; y < 640; y++ {
			for x := 0; x < 640; x++ {
				photo.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
			}
		}
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, photo); err != nil {
			t.Fatal(err)
		}
		prepared, _, err := prepareHeroPicture(encoded.Bytes())
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if _, err := validateHeroPicture(prepared); err != nil {
			t.Fatalf("the prepared picture does not satisfy the head unit: %v", err)
		}
	})
	t.Run("rejects non-images and empty input", func(t *testing.T) {
		if _, _, err := prepareHeroPicture([]byte("not an image")); err == nil {
			t.Fatal("a non-image was accepted")
		}
		if _, _, err := prepareHeroPicture(nil); err == nil {
			t.Fatal("an empty picture was accepted")
		}
	})
	t.Run("fully transparent", func(t *testing.T) {
		blank := image.NewNRGBA(image.Rect(0, 0, 400, 300))
		var out bytes.Buffer
		if err := png.Encode(&out, blank); err != nil {
			t.Fatal(err)
		}
		if _, _, err := prepareHeroPicture(out.Bytes()); err == nil || !strings.Contains(err.Error(), "no visible content") {
			t.Fatalf("error = %v", err)
		}
	})
}

// ---- discovery ----

func TestDescribeHeroPath(t *testing.T) {
	cases := []struct {
		path                string
		series, brand, line string
		tree, form          string
	}{
		{heroTestLiveDir + "hero_myvehicle_F22", "F22", "bmw", "id6l", "ID5", "file"},
		{heroTestMLive + "hero_myvehicle_F90", "F90", "bmwm", "id6l", "ID5", "file"},
		{heroLiveRoot + "/ID5/data/ro/bmw/id6l/assetDB/Domains/Main/Heroes/hero_myvehicle_F36/id6hero_f36.png",
			"F36", "bmw", "id6l", "ID5", "directory"},
		{heroLiveRoot + "/ID5/data/ro/mini/id6l/widgetasset/hero_myvehicle_F60", "F60", "mini", "id6l", "ID5", "file"},
		{"/fs/sda0/opt/hmi/ID5/data/ro/bmw/id6l/assetDB/something_else.png", "", "bmw", "id6l", "ID5", ""},
	}
	for _, tc := range cases {
		series, brand, line, tree, form := describeHeroPath(tc.path)
		if series != tc.series || brand != tc.brand || line != tc.line || tree != tc.tree || form != tc.form {
			t.Errorf("%s = %s/%s/%s/%s/%s, want %s/%s/%s/%s/%s",
				tc.path, series, brand, line, tree, form, tc.series, tc.brand, tc.line, tc.tree, tc.form)
		}
	}
}

func TestSafeHeroPath(t *testing.T) {
	for _, good := range []string{
		heroTestLiveDir + "hero_myvehicle_F22",
		heroTestRepoDir + "hero_myvehicle_F22",
	} {
		if !safeHeroPath(good) && !safeHeroRepoPath(good) {
			t.Errorf("%s was rejected", good)
		}
	}
	for _, bad := range []string{
		"/fs/sda0/opt/hmi/ID5/x; rm -rf /fs/sda0",
		"/fs/sda0/opt/hmi/ID5/$(reboot)",
		"/fs/sda0/opt/hmi/ID5/data/ro/bmw/../../conn/bin/carplay/mm-ipod",
		"/tmp/hero_myvehicle_F22",
		"hero_myvehicle_F22",
	} {
		if safeHeroPath(bad) || safeHeroRepoPath(bad) {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func TestParseHeroProfile(t *testing.T) {
	h := stockHeroHU(t, "F22", "F90")
	h.files[heroTestLiveDir+"hero_myvehicle_F22.orig"] = heroPNG(t, "backup")
	h.files[heroTestLiveDir+"hero_myvehicle_F22.new"] = heroPNG(t, "leftover")
	h.dirs["/fs/sda0/opt/hmi/ID5/data/ro/bmw/id6l/assetDB/Domains/Main/Heroes/hero_myvehicle_F36"] = true
	h.files["/fs/sda0/opt/hmi/ID5/data/ro/bmw/id6l/assetDB/Domains/Main/Heroes/hero_myvehicle_F36/id6hero_f36.png"] = heroPNG(t, "dir")
	prof, err := collectHeroProfile(h)
	if err != nil {
		t.Fatal(err)
	}
	if prof.Firmware != "NBTevo_Y24073J" {
		t.Fatalf("firmware = %q", prof.Firmware)
	}
	byPath := map[string]heroCandidate{}
	for _, c := range prof.Candidates {
		byPath[c.Path] = c
	}
	f22 := byPath[heroTestLiveDir+"hero_myvehicle_F22"]
	if f22.Series != "F22" || f22.Brand != "bmw" || f22.Line != "id6l" || f22.Form != "file" || f22.Kind != "file" {
		t.Fatalf("F22 candidate = %+v", f22)
	}
	if !f22.Backup || !f22.Leftover || !f22.Repo || f22.Size == 0 || f22.RepoSize == 0 {
		t.Fatalf("F22 evidence is incomplete: %+v", f22)
	}
	if f22.RepoPath != heroTestRepoDir+"hero_myvehicle_F22" {
		t.Fatalf("repository path = %q", f22.RepoPath)
	}
	f90 := byPath[heroTestMLive+"hero_myvehicle_F90"]
	if f90.Brand != "bmwm" || f90.Backup || f90.Leftover {
		t.Fatalf("F90 candidate = %+v", f90)
	}
	inner := byPath["/fs/sda0/opt/hmi/ID5/data/ro/bmw/id6l/assetDB/Domains/Main/Heroes/hero_myvehicle_F36/id6hero_f36.png"]
	if inner.Form != "directory" || inner.Series != "F36" {
		t.Fatalf("directory-form candidate = %+v", inner)
	}
	if got := heroSeriesList(prof); len(got) != 2 || got[0] != "F22" || got[1] != "F90" {
		t.Fatalf("series list = %v", got)
	}

	t.Run("an incomplete profile is refused", func(t *testing.T) {
		if _, err := parseHeroProfile([]byte("firmware=NBTevo_X\n")); err == nil {
			t.Fatal("a profile without the sentinel was accepted")
		}
	})
	t.Run("no candidates", func(t *testing.T) {
		prof, err := parseHeroProfile([]byte("firmware=\nprofile=done\n"))
		if err != nil || len(prof.Candidates) != 0 {
			t.Fatalf("profile = %+v, err = %v", prof, err)
		}
	})
}

// ---- state classification ----

func TestHeroStateClassification(t *testing.T) {
	const series = "F22"
	live := heroTestLiveDir + "hero_myvehicle_" + series
	factory := heroPNG(t, "factory-"+series)
	custom := heroPNG(t, "custom")

	t.Run("stock", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		if _, _, state := heroState(t, h, series, nil); state != "stock" {
			t.Fatalf("state = %s", state)
		}
	})
	t.Run("managed", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.files[live] = custom
		h.files[live+".orig"] = bytes.Clone(factory)
		ops := []heroOp{{Action: "install", State: heroAwaitingVisible, ImageDigest: digest(custom),
			Originals: map[string]string{live: digest(factory)}, Target: "t"}}
		if _, _, state := heroState(t, h, series, ops); state != "managed" {
			t.Fatalf("state = %s", state)
		}
	})
	t.Run("managed is cleared by a later removal", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		newer := heroOp{Action: "remove", State: heroRemoved, CreatedAt: timeNowPlus(1)}
		older := heroOp{Action: "install", State: heroInstalled, ImageDigest: digest(custom),
			Originals: map[string]string{live: digest(factory)}, CreatedAt: timeNowPlus(0)}
		ops := targetHeroOps([]heroOp{older, newer}, "")
		if _, _, state := heroState(t, h, series, ops); state != "stock" {
			t.Fatalf("state = %s", state)
		}
	})
	t.Run("interrupted by a leftover", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.files[live+".new"] = custom
		if _, _, state := heroState(t, h, series, nil); state != "interrupted" {
			t.Fatalf("state = %s", state)
		}
	})
	t.Run("interrupted by a missing live path", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		delete(h.files, live)
		h.files[live+".orig"] = bytes.Clone(factory)
		if _, _, state := heroState(t, h, series, nil); state != "interrupted" {
			t.Fatalf("state = %s", state)
		}
	})
	t.Run("damaged when the backup does not verify", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.files[live] = custom
		h.files[live+".orig"] = heroPNG(t, "something-else")
		ops := []heroOp{{Action: "install", State: heroAwaitingVisible, ImageDigest: digest(custom),
			Originals: map[string]string{live: digest(factory)}}}
		if _, _, state := heroState(t, h, series, ops); state != "damaged" {
			t.Fatalf("state = %s", state)
		}
	})
	t.Run("foreign when someone else replaced it", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.files[live] = custom
		if _, _, state := heroState(t, h, series, nil); state != "foreign" {
			t.Fatalf("state = %s", state)
		}
	})
	t.Run("a truncated read is refused", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.sizeBias = 1 // the unit reports one byte more than arrives
		prof, err := collectHeroProfile(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := heroTargetsFor(h, prof, series); err == nil || !strings.Contains(err.Error(), "could not be read completely") {
			t.Fatalf("a truncated read was accepted: %v", err)
		}
	})
	t.Run("unknown without a repository copy", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		delete(h.files, heroTestRepoDir+"hero_myvehicle_"+series)
		if _, _, state := heroState(t, h, series, nil); state != "unknown" {
			t.Fatalf("state = %s", state)
		}
	})
	t.Run("directory form is reported, not written", func(t *testing.T) {
		useHeroTestJournal(t)
		h := &heroHU{firmware: "NBTevo_Y24073J", files: map[string][]byte{}, dirs: map[string]bool{}}
		dir := heroTestLiveDir + "hero_myvehicle_F36"
		h.dirs[dir] = true
		h.files[dir+"/id6hero_f36.png"] = heroPNG(t, "entry")
		h.files[strings.Replace(dir, heroLiveRoot, heroRepoRoot, 1)+"/id6hero_f36.png"] = heroPNG(t, "entry")
		prof, err := collectHeroProfile(h)
		if err != nil {
			t.Fatal(err)
		}
		targets, directoryForm, err := heroTargetsFor(h, prof, "F36")
		if err != nil {
			t.Fatal(err)
		}
		if len(targets) != 0 || len(directoryForm) == 0 {
			t.Fatalf("targets = %v, directoryForm = %v", targets, directoryForm)
		}
		ev := evaluateHero("unknown", "F36", prof, targets, directoryForm, nil)
		if ev.Status != "unconfirmed" || !strings.Contains(strings.Join(ev.Reasons, " "), "directory") {
			t.Fatalf("evaluation = %s %v", ev.Status, ev.Reasons)
		}
	})
}

func timeNowPlus(seconds int) time.Time {
	return time.Now().Add(time.Duration(seconds) * time.Second)
}

// ---- evaluation ----

func TestEvaluateHero(t *testing.T) {
	const series = "F22"
	useHeroTestJournal(t)
	h := stockHeroHU(t, series, "F15")
	prof, targets, state := heroState(t, h, series, nil)

	t.Run("stock offers installation", func(t *testing.T) {
		ev := evaluateHero(state, series, prof, targets, nil, nil)
		if ev.Status != "available" || len(ev.Actions) != 1 || ev.Actions[0] != "preview-install" {
			t.Fatalf("evaluation = %s %v", ev.Status, ev.Actions)
		}
	})
	t.Run("an unconfirmed series lists what the unit carries", func(t *testing.T) {
		ev := evaluateHero("unknown", "", prof, nil, nil, nil)
		joined := strings.Join(ev.Reasons, " ")
		if ev.Status != "unconfirmed" || !strings.Contains(joined, "F15") || !strings.Contains(joined, "F22") {
			t.Fatalf("evaluation = %s %v", ev.Status, ev.Reasons)
		}
	})
	t.Run("a unit with no hero assets is incompatible", func(t *testing.T) {
		ev := evaluateHero("unknown", series, heroProfile{}, nil, nil, nil)
		if ev.Status != "incompatible" || len(ev.Actions) != 0 {
			t.Fatalf("evaluation = %s %v", ev.Status, ev.Actions)
		}
	})
	t.Run("a foreign modification blocks everything", func(t *testing.T) {
		h := stockHeroHU(t, series)
		h.files[heroTestLiveDir+"hero_myvehicle_"+series] = heroPNG(t, "someone-else")
		prof, targets, state := heroState(t, h, series, nil)
		ev := evaluateHero(state, series, prof, targets, nil, nil)
		if ev.Status != "conflicting" || len(ev.Actions) != 0 {
			t.Fatalf("evaluation = %s %v", ev.Status, ev.Actions)
		}
	})
	t.Run("an unsupported unit stays blocked", func(t *testing.T) {
		ops := []heroOp{{Action: "invisible", State: heroUnsupported}}
		ev := evaluateHero("stock", series, prof, targets, nil, ops)
		if ev.Status != "unsupported" || len(ev.Actions) != 0 {
			t.Fatalf("evaluation = %s %v", ev.Status, ev.Actions)
		}
		if !strings.Contains(strings.Join(ev.Reasons, " "), "never appeared") {
			t.Fatalf("reasons = %v", ev.Reasons)
		}
	})
	t.Run("a damaged unit offers recovery only with evidence", func(t *testing.T) {
		h := stockHeroHU(t, series)
		h.files[heroTestLiveDir+"hero_myvehicle_"+series+".orig"] = heroPNG(t, "orphan-backup")
		prof, targets, state := heroState(t, h, series, nil)
		if state != "damaged" {
			t.Fatalf("state = %s", state)
		}
		if ev := evaluateHero(state, series, prof, targets, nil, nil); len(ev.Actions) != 0 {
			t.Fatalf("recovery was offered without evidence: %v", ev.Actions)
		}
		withEvidence := []heroOp{{Action: "install", State: heroRecoveryRequired,
			Originals: map[string]string{heroTestLiveDir + "hero_myvehicle_" + series: digest(heroPNG(t, "factory-"+series))}}}
		ev := evaluateHero(state, series, prof, targets, nil, withEvidence)
		if len(ev.Actions) != 1 || ev.Actions[0] != "preview-recover" {
			t.Fatalf("actions = %v", ev.Actions)
		}
	})
}

// ---- lifecycle ----

func TestHeroInstallVisibleRemoveLifecycle(t *testing.T) {
	useHeroTestJournal(t)
	const series, head = "F22", "10.0.0.21"
	live := heroTestLiveDir + "hero_myvehicle_" + series
	h := stockHeroHU(t, series, "F15")
	factory := bytes.Clone(h.files[live])
	custom := heroPNG(t, "my-own-car")
	check := request{Hero: "check", HeroSeries: series, Fingerprint: "SHA256:fp"}
	confirm := func(token string) request {
		return request{Hero: "confirm", HeroToken: token, HeroSeries: series, Fingerprint: "SHA256:fp"}
	}

	result := performHero(check, h, head)
	if result.State != "checked" || !strings.Contains(result.Message, "AVAILABLE") {
		t.Fatalf("check on a stock unit: %s\n%s", result.State, result.Message)
	}
	for _, want := range []string{"hero_assets_found: 2", series + " (driver-confirmed)", live} {
		if !strings.Contains(result.Message, want) {
			t.Fatalf("the status is missing %q:\n%s", want, result.Message)
		}
	}

	preview := performHero(heroRequestFor("preview", "install", series, "upload", custom), h, head)
	if preview.State != "preview" || preview.Token == "" {
		t.Fatalf("preview: %s %s", preview.State, preview.Message)
	}
	for _, want := range []string{head, series, live, digest(custom), ".orig", "restart iDrive while parked"} {
		if !strings.Contains(preview.Message, want) {
			t.Fatalf("the preview is missing %q:\n%s", want, preview.Message)
		}
	}
	if !bytes.Equal(h.files[live], factory) || h.files[live+".orig"] != nil {
		t.Fatal("a preview mutated the head unit")
	}

	result = performHero(confirm(preview.Token), h, head)
	if result.State != heroAwaitingVisible {
		t.Fatalf("install state = %s (%s)", result.State, result.Message)
	}
	if !bytes.Equal(h.files[live], custom) {
		t.Fatal("the picture was not installed")
	}
	if !bytes.Equal(h.files[live+".orig"], factory) {
		t.Fatal("the factory picture was not preserved")
	}
	if h.files[live+".new"] != nil {
		t.Fatal("a temporary file was left beside the live path")
	}
	if h.writable {
		t.Fatal("the system volume was left writable")
	}
	for p := range h.files {
		if strings.HasPrefix(p, heroStageRoot) {
			t.Fatalf("the staging folder was not cleaned up: %s", p)
		}
	}
	if !strings.Contains(result.Message, "unsupported") {
		t.Fatalf("the installer did not explain the visual confirmation: %s", result.Message)
	}
	if saved := loadHeroOps(); len(saved) != 1 || saved[0].State != heroAwaitingVisible {
		t.Fatalf("journal = %+v", saved)
	}
	if saved := loadHeroOps(); saved[0].Originals[live] != digest(factory) || saved[0].ImageDigest != digest(custom) {
		t.Fatalf("the journal does not record the evidence: %+v", saved[0])
	}

	result = performHero(check, h, head)
	if !strings.Contains(result.Message, "INSTALLED") {
		t.Fatalf("check after install: %s", result.Message)
	}
	if len(result.Actions) != 3 || result.Actions[0] != "preview-visible" || result.Actions[2] != "preview-remove" {
		t.Fatalf("actions after install = %v", result.Actions)
	}

	// The driver reports what they see; only then is it installed.
	preview = performHero(request{Hero: "preview", HeroOp: "visible", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
	result = performHero(confirm(preview.Token), h, head)
	if result.State != heroInstalled {
		t.Fatalf("visible state = %s (%s)", result.State, result.Message)
	}
	if !bytes.Equal(h.files[live], custom) {
		t.Fatal("the confirmation changed the picture")
	}

	preview = performHero(request{Hero: "preview", HeroOp: "remove", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
	result = performHero(confirm(preview.Token), h, head)
	if result.State != heroRemoved {
		t.Fatalf("remove state = %s (%s)", result.State, result.Message)
	}
	if !bytes.Equal(h.files[live], factory) {
		t.Fatal("the factory picture was not restored")
	}
	if h.files[live+".orig"] != nil {
		t.Fatal("the preserved copy was left behind")
	}
	result = performHero(check, h, head)
	if !strings.Contains(result.Message, "AVAILABLE") {
		t.Fatalf("check after removal: %s", result.Message)
	}
}

func TestHeroInstallFailures(t *testing.T) {
	const series, head = "F22", "10.0.0.22"
	live := heroTestLiveDir + "hero_myvehicle_" + series

	t.Run("the volume cannot be made writable", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.failMount = true
		factory := bytes.Clone(h.files[live])
		result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
		if result.State != heroFailed || !strings.Contains(result.Message, "still stock") {
			t.Fatalf("state = %s (%s)", result.State, result.Message)
		}
		if !bytes.Equal(h.files[live], factory) || h.files[live+".orig"] != nil {
			t.Fatal("a failed mount changed the head unit")
		}
	})
	t.Run("the picture cannot be staged", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.failStaging = true
		factory := bytes.Clone(h.files[live])
		result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
		if result.State != heroFailed || !strings.Contains(result.Message, "could not stage the picture") {
			t.Fatalf("state = %s (%s)", result.State, result.Message)
		}
		if !bytes.Equal(h.files[live], factory) {
			t.Fatal("a failed upload changed the head unit")
		}
	})
	t.Run("the staged picture does not read back identically", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.corruptStaging = true
		factory := bytes.Clone(h.files[live])
		result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
		if result.State != heroFailed || !strings.Contains(result.Message, "did not verify") {
			t.Fatalf("state = %s (%s)", result.State, result.Message)
		}
		if !bytes.Equal(h.files[live], factory) || h.files[live+".orig"] != nil {
			t.Fatal("an unverified upload changed the head unit")
		}
	})
	t.Run("the copy into place fails", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.failCopy = true
		factory := bytes.Clone(h.files[live])
		result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
		if result.State != heroFailed {
			t.Fatalf("state = %s (%s)", result.State, result.Message)
		}
		if !bytes.Equal(h.files[live], factory) || h.files[live+".orig"] != nil {
			t.Fatal("a failed copy changed the head unit")
		}
	})
	t.Run("a failed rename rolls every sidecar back", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.failRename = true
		factory := bytes.Clone(h.files[live])
		result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
		if result.State != heroFailed || !strings.Contains(result.Message, "still stock") {
			t.Fatalf("state = %s (%s)", result.State, result.Message)
		}
		if !bytes.Equal(h.files[live], factory) {
			t.Fatal("the live picture changed even though the rename failed")
		}
		if h.files[live+".orig"] != nil || h.files[live+".new"] != nil {
			t.Fatal("the failed transaction left sidecars behind")
		}
		if h.writable {
			t.Fatal("the system volume was left writable")
		}
		// The unit is still stock, so it stays installable rather than
		// dropping into a recovery state nobody needs.
		check := performHero(request{Hero: "check", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
		if !strings.Contains(check.Message, "AVAILABLE") || len(check.Actions) != 1 || check.Actions[0] != "preview-install" {
			t.Fatalf("check after the rollback: %v\n%s", check.Actions, check.Message)
		}
	})
	t.Run("the connection drops mid-transaction", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.dropOnRename = true // the session dies before the guard can clean up
		factory := bytes.Clone(h.files[live])
		result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
		if result.State != heroRecoveryRequired {
			t.Fatalf("state = %s (%s)", result.State, result.Message)
		}
		if !bytes.Equal(h.files[live], factory) {
			t.Fatal("the live picture changed before the drop")
		}
		if h.files[live+".orig"] == nil {
			t.Fatal("the preserved factory picture is gone, so there is nothing to recover from")
		}
		h.dropOnRename = false
		check := performHero(request{Hero: "check", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
		if !strings.Contains(check.Message, "UNCONFIRMED") || len(check.Actions) != 1 || check.Actions[0] != "preview-recover" {
			t.Fatalf("check after the interruption: %s %v\n%s", check.State, check.Actions, check.Message)
		}
		preview := performHero(request{Hero: "preview", HeroOp: "recover", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
		result = performHero(request{Hero: "confirm", HeroToken: preview.Token, HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
		if result.State != heroRecovered {
			t.Fatalf("recover state = %s (%s)", result.State, result.Message)
		}
		if !bytes.Equal(h.files[live], factory) || h.files[live+".orig"] != nil || h.files[live+".new"] != nil {
			t.Fatal("recovery did not return the target to the verified factory state")
		}
		if _, _, state := heroState(t, h, series, targetHeroOps(loadHeroOps(), head+" SHA256:fp")); state != "stock" {
			t.Fatalf("state after recovery = %s", state)
		}
	})
	t.Run("a non-stock live picture is never overwritten", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		h.files[live] = heroPNG(t, "someone-else")
		before := bytes.Clone(h.files[live])
		result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
		if result.State == heroAwaitingVisible {
			t.Fatal("a foreign modification was overwritten")
		}
		if !bytes.Equal(h.files[live], before) {
			t.Fatal("a blocked install changed the head unit")
		}
	})
}

// heroInstallFlow runs preview → confirm for an uploaded picture.
func heroInstallFlow(t *testing.T, h *heroHU, head, series string, picture []byte) outcome {
	t.Helper()
	preview := performHero(heroRequestFor("preview", "install", series, "upload", picture), h, head)
	if preview.State != "preview" {
		return preview
	}
	return performHero(request{Hero: "confirm", HeroToken: preview.Token, HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
}

func TestHeroInvisibleRevertsAndBlocks(t *testing.T) {
	useHeroTestJournal(t)
	const series, head = "F22", "10.0.0.23"
	live := heroTestLiveDir + "hero_myvehicle_" + series
	h := stockHeroHU(t, series)
	factory := bytes.Clone(h.files[live])

	result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
	if result.State != heroAwaitingVisible {
		t.Fatalf("install state = %s (%s)", result.State, result.Message)
	}
	preview := performHero(request{Hero: "preview", HeroOp: "invisible", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
	if preview.State != "preview" || !strings.Contains(preview.Message, "unsupported") {
		t.Fatalf("preview: %s %s", preview.State, preview.Message)
	}
	result = performHero(request{Hero: "confirm", HeroToken: preview.Token, HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
	if result.State != heroUnsupported {
		t.Fatalf("state = %s (%s)", result.State, result.Message)
	}
	if !bytes.Equal(h.files[live], factory) || h.files[live+".orig"] != nil {
		t.Fatal("the factory picture was not restored")
	}
	// Installation stays blocked on this unit: a verified write already proved
	// that the HMI resolves the hero somewhere else.
	check := performHero(request{Hero: "check", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
	if !strings.Contains(check.Message, "UNSUPPORTED") || len(check.Actions) != 0 {
		t.Fatalf("check after a non-effect: %v\n%s", check.Actions, check.Message)
	}
	if blocked := heroInstallFlow(t, h, head, series, heroPNG(t, "another")); blocked.State == "preview" {
		t.Fatal("an unsupported unit received a new preview")
	}
}

func TestHeroPreviewBinding(t *testing.T) {
	useHeroTestJournal(t)
	const series, head = "F22", "10.0.0.24"
	live := heroTestLiveDir + "hero_myvehicle_" + series
	custom := heroPNG(t, "custom")
	preview := func(h *heroHU, series string) outcome {
		return performHero(heroRequestFor("preview", "install", series, "upload", custom), h, head)
	}
	confirm := func(token, series string) request {
		return request{Hero: "confirm", HeroToken: token, HeroSeries: series, Fingerprint: "SHA256:fp"}
	}

	t.Run("the head unit changed since the preview", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		first := preview(h, series)
		h.files[live] = heroPNG(t, "changed-behind-our-back")
		second := performHero(confirm(first.Token, series), h, head)
		if second.State == heroAwaitingVisible || !strings.Contains(second.Message, "changed since the preview") {
			t.Fatalf("a stale preview was executed: %s %s", second.State, second.Message)
		}
		if h.files[live+".orig"] != nil {
			t.Fatal("a stale confirmation mutated the head unit")
		}
	})
	t.Run("a different head unit", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		first := preview(h, series)
		other := confirm(first.Token, series)
		other.Fingerprint = "SHA256:different"
		if result := performHero(other, h, head); !strings.Contains(result.Message, "different head unit") {
			t.Fatalf("a changed target was accepted: %s", result.Message)
		}
	})
	t.Run("a different series", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series, "F15")
		first := preview(h, series)
		if result := performHero(confirm(first.Token, "F15"), h, head); !strings.Contains(result.Message, "series changed") {
			t.Fatalf("a changed series was accepted: %s", result.Message)
		}
	})
	t.Run("a token is single-use", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		first := preview(h, series)
		if result := performHero(confirm(first.Token, series), h, head); result.State != heroAwaitingVisible {
			t.Fatalf("confirm: %s %s", result.State, result.Message)
		}
		if result := performHero(confirm(first.Token, series), h, head); !strings.Contains(result.Message, "no longer bound") {
			t.Fatalf("a used token was accepted again: %s", result.Message)
		}
	})
	t.Run("blocked states never receive a preview", func(t *testing.T) {
		useHeroTestJournal(t)
		for name, mutate := range map[string]func(*heroHU){
			"foreign":      func(h *heroHU) { h.files[live] = heroPNG(t, "foreign") },
			"no series":    func(h *heroHU) { delete(h.files, live) },
			"no repo":      func(h *heroHU) { delete(h.files, heroTestRepoDir+"hero_myvehicle_"+series) },
			"leftover":     func(h *heroHU) { h.files[live+".new"] = heroPNG(t, "leftover") },
			"orphan .orig": func(h *heroHU) { h.files[live+".orig"] = heroPNG(t, "orphan") },
		} {
			h := stockHeroHU(t, series)
			mutate(h)
			before := bytes.Clone(h.files[live])
			if result := preview(h, series); result.State == "preview" {
				t.Fatalf("%s: a blocked target received a preview: %s", name, result.Message)
			}
			if !bytes.Equal(h.files[live], before) || h.files[live+".orig"] != nil && name != "orphan .orig" {
				t.Fatalf("%s: a blocked preview mutated the head unit", name)
			}
		}
	})
	t.Run("the same picture is not reinstalled", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		already := heroPNG(t, "already-there")
		h.files[live] = bytes.Clone(already)
		h.files[heroTestRepoDir+"hero_myvehicle_"+series] = bytes.Clone(already)
		result := performHero(heroRequestFor("preview", "install", series, "upload", already), h, head)
		if result.State == "preview" || !strings.Contains(result.Message, "already in place") {
			t.Fatalf("result = %s %s", result.State, result.Message)
		}
	})
	t.Run("removal needs a managed installation", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		result := performHero(request{Hero: "preview", HeroOp: "remove", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
		if result.State == "preview" || !strings.Contains(result.Message, "only for a picture this installer placed") {
			t.Fatalf("result = %s %s", result.State, result.Message)
		}
	})
}

func TestHeroFactorySource(t *testing.T) {
	useHeroTestJournal(t)
	const series, head = "F22", "10.0.0.25"
	live := heroTestLiveDir + "hero_myvehicle_" + series
	h := stockHeroHU(t, series, "F15", "F90")
	factory15 := bytes.Clone(h.files[heroTestLiveDir+"hero_myvehicle_F15"])
	factory22 := bytes.Clone(h.files[live])

	preview := performHero(heroRequestFor("preview", "install", series, "factory", nil), h, head)
	if preview.State == "preview" {
		t.Fatal("a factory source without a series was accepted")
	}
	request15 := heroRequestFor("preview", "install", series, "factory", nil)
	request15.HeroFrom = "F15"
	preview = performHero(request15, h, head)
	if preview.State != "preview" {
		t.Fatalf("preview: %s %s", preview.State, preview.Message)
	}
	if !strings.Contains(preview.Message, heroTestLiveDir+"hero_myvehicle_F15") {
		t.Fatalf("the preview does not name the factory source:\n%s", preview.Message)
	}
	result := performHero(request{Hero: "confirm", HeroToken: preview.Token, HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
	if result.State != heroAwaitingVisible {
		t.Fatalf("state = %s (%s)", result.State, result.Message)
	}
	if !bytes.Equal(h.files[live], factory15) {
		t.Fatal("the factory picture of another series was not installed")
	}
	if !bytes.Equal(h.files[live+".orig"], factory22) {
		t.Fatal("the factory picture of this car was not preserved")
	}
	if !bytes.Equal(h.files[heroTestLiveDir+"hero_myvehicle_F15"], factory15) {
		t.Fatal("the source picture was modified")
	}

	t.Run("the same series is refused", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series, "F15")
		same := heroRequestFor("preview", "install", series, "factory", nil)
		same.HeroFrom = series
		if result := performHero(same, h, head); result.State == "preview" || !strings.Contains(result.Message, "nothing to change") {
			t.Fatalf("result = %s %s", result.State, result.Message)
		}
	})
	t.Run("an absent series is refused", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series)
		absent := heroRequestFor("preview", "install", series, "factory", nil)
		absent.HeroFrom = "G99"
		if result := performHero(absent, h, head); result.State == "preview" || !strings.Contains(result.Message, "no file-form hero picture") {
			t.Fatalf("result = %s %s", result.State, result.Message)
		}
	})
	t.Run("a factory picture that fails validation is refused", func(t *testing.T) {
		useHeroTestJournal(t)
		h := stockHeroHU(t, series, "F15")
		h.files[heroTestLiveDir+"hero_myvehicle_F15"] = []byte("not a png at all, just some bytes here")
		bad := heroRequestFor("preview", "install", series, "factory", nil)
		bad.HeroFrom = "F15"
		if result := performHero(bad, h, head); result.State == "preview" || !strings.Contains(result.Message, "cannot be used") {
			t.Fatalf("result = %s %s", result.State, result.Message)
		}
	})
}

func TestHeroJournalIsSeparateFromCluster(t *testing.T) {
	useHeroTestJournal(t)
	clusterJournalOverride = filepath.Join(t.TempDir(), "cluster6wa-journal.json")
	t.Cleanup(func() { clusterJournalOverride = "" })
	const series, head = "F22", "10.0.0.26"
	h := stockHeroHU(t, series)
	if result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom")); result.State != heroAwaitingVisible {
		t.Fatalf("install: %s %s", result.State, result.Message)
	}

	clusterOp := newClusterOp(head+" SHA256:fp", "install", "digest")
	if err := saveClusterOp(&clusterOp); err != nil {
		t.Fatal(err)
	}
	for _, op := range loadHeroOps() {
		if strings.HasPrefix(op.ID, "op-") {
			t.Fatalf("a 6WA operation leaked into the vehicle-image journal: %+v", op)
		}
		if op.Target != head+" SHA256:fp" {
			t.Fatalf("the journal is not keyed by target: %+v", op)
		}
	}
	for _, op := range targetClusterOps(loadClusterOps(), head+" SHA256:fp") {
		if strings.HasPrefix(op.ID, "hero-") {
			t.Fatalf("a vehicle-image operation leaked into the 6WA journal: %+v", op)
		}
	}
	// The journal carries digests and paths, never credentials.
	data, err := os.ReadFile(heroJournalFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"password", "Password", "ts&SK412", "Entry0"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("the journal contains %q", secret)
		}
	}
	if !strings.Contains(string(data), heroTestLiveDir+"hero_myvehicle_"+series) {
		t.Fatal("the journal does not record the path it changed")
	}
}

func TestHeroRequestValidation(t *testing.T) {
	useHeroTestJournal(t)
	if result := performHeroRequest(request{Hero: "check", EntryNav: true}); !strings.Contains(result.Message, "NBT Evo") {
		t.Fatalf("EntryNav2 was accepted: %s", result.Message)
	}
	if result := performHeroRequest(request{Hero: "preview", HeroOp: "sideload"}); !strings.Contains(result.Message, "one vehicle image operation") {
		t.Fatalf("an unknown operation was accepted: %s", result.Message)
	}
	if result := performHeroRequest(request{Hero: "confirm"}); !strings.Contains(result.Message, "not bound to a preview") {
		t.Fatalf("a confirmation without a token was accepted: %s", result.Message)
	}
	if result := performHeroRequest(request{Hero: "sideload"}); !strings.Contains(result.Message, "Unknown vehicle image operation") {
		t.Fatalf("an unknown action was accepted: %s", result.Message)
	}
	if result := performHeroRequest(request{Hero: "prepare", HeroImage: "not base64!"}); !strings.Contains(result.Message, "could not be read") {
		t.Fatalf("a bad picture was accepted: %s", result.Message)
	}
}

func TestHeroPrepareOutcome(t *testing.T) {
	useHeroTestJournal(t)
	photo := image.NewNRGBA(image.Rect(0, 0, 1000, 600))
	for y := 100; y < 500; y++ {
		for x := 200; x < 800; x++ {
			i := photo.PixOffset(x, y)
			photo.Pix[i+0], photo.Pix[i+1], photo.Pix[i+2], photo.Pix[i+3] = 240, 240, 240, 255
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, photo); err != nil {
		t.Fatal(err)
	}
	result := performHeroRequest(request{Hero: "prepare", HeroImage: base64.StdEncoding.EncodeToString(encoded.Bytes())})
	if result.State != "prepared" || result.Data == "" {
		t.Fatalf("prepare: %s %s", result.State, result.Message)
	}
	prepared, err := base64.StdEncoding.DecodeString(result.Data)
	if err != nil {
		t.Fatal(err)
	}
	picture, err := validateHeroPicture(prepared)
	if err != nil {
		t.Fatalf("the prepared picture does not satisfy the head unit: %v", err)
	}
	if !strings.Contains(result.Message, picture.digest) {
		t.Fatalf("the report does not carry the digest:\n%s", result.Message)
	}
}

// ---- several candidates for one series ----

// dualHeroHU builds the ambiguous case: the same series present in two brand
// trees, with different factory bytes in each, so the recorded originals have
// to be per path.
func dualHeroHU(t *testing.T, series string) (*heroHU, []string) {
	t.Helper()
	h := &heroHU{firmware: "NBTevo_Y24073J", files: map[string][]byte{}, dirs: map[string]bool{}}
	var paths []string
	for _, brand := range []string{"bmw", "bmwm"} {
		dir := heroLiveRoot + "/ID5/data/ro/" + brand + "/id6l/assetDB/Domains/Main/Heroes/"
		factory := heroPNG(t, "factory-"+brand+"-"+series)
		h.files[dir+"hero_myvehicle_"+series] = factory
		h.files[strings.Replace(dir, heroLiveRoot, heroRepoRoot, 1)+"hero_myvehicle_"+series] = bytes.Clone(factory)
		paths = append(paths, dir+"hero_myvehicle_"+series)
	}
	return h, paths
}

func TestHeroMultipleCandidates(t *testing.T) {
	const series, head = "F22", "10.0.0.31"
	custom := heroPNG(t, "my-car")

	t.Run("one transaction writes every candidate", func(t *testing.T) {
		useHeroTestJournal(t)
		h, paths := dualHeroHU(t, series)
		factories := map[string][]byte{}
		for _, p := range paths {
			factories[p] = bytes.Clone(h.files[p])
		}
		preview := performHero(heroRequestFor("preview", "install", series, "upload", custom), h, head)
		if preview.State != "preview" {
			t.Fatalf("preview: %s %s", preview.State, preview.Message)
		}
		for _, p := range paths {
			if !strings.Contains(preview.Message, p) {
				t.Fatalf("the preview does not list %s:\n%s", p, preview.Message)
			}
		}
		result := performHero(request{Hero: "confirm", HeroToken: preview.Token, HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
		if result.State != heroAwaitingVisible {
			t.Fatalf("state = %s (%s)", result.State, result.Message)
		}
		for _, p := range paths {
			if !bytes.Equal(h.files[p], custom) {
				t.Fatalf("%s was not written", p)
			}
			if !bytes.Equal(h.files[p+".orig"], factories[p]) {
				t.Fatalf("%s.orig does not preserve that tree's own factory picture", p)
			}
		}
		// The journal keeps one digest per path, because the two trees do not
		// carry the same bytes.
		op := targetHeroOps(loadHeroOps(), head+" SHA256:fp")[0]
		if len(op.Originals) != 2 || op.Originals[paths[0]] == op.Originals[paths[1]] {
			t.Fatalf("the journal does not record per-path evidence: %+v", op.Originals)
		}
		for _, p := range paths {
			if op.Originals[p] != digest(factories[p]) {
				t.Fatalf("the recorded digest for %s is wrong", p)
			}
		}
		// Removal restores each tree's own picture.
		preview = performHero(request{Hero: "preview", HeroOp: "remove", HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
		result = performHero(request{Hero: "confirm", HeroToken: preview.Token, HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
		if result.State != heroRemoved {
			t.Fatalf("remove state = %s (%s)", result.State, result.Message)
		}
		for _, p := range paths {
			if !bytes.Equal(h.files[p], factories[p]) {
				t.Fatalf("%s was not restored to its own factory picture", p)
			}
		}
	})

	t.Run("a failure on the second candidate leaves both untouched", func(t *testing.T) {
		useHeroTestJournal(t)
		h, paths := dualHeroHU(t, series)
		factories := map[string][]byte{}
		for _, p := range paths {
			factories[p] = bytes.Clone(h.files[p])
		}
		h.failCopyPath = paths[1] + ".new"
		result := heroInstallFlow(t, h, head, series, custom)
		if result.State != heroFailed || !strings.Contains(result.Message, "still stock") {
			t.Fatalf("state = %s (%s)", result.State, result.Message)
		}
		for _, p := range paths {
			if !bytes.Equal(h.files[p], factories[p]) {
				t.Fatalf("%s was written even though the transaction failed", p)
			}
			if h.files[p+".orig"] != nil || h.files[p+".new"] != nil {
				t.Fatalf("%s kept a sidecar after the rollback", p)
			}
		}
		if _, _, state := heroState(t, h, series, targetHeroOps(loadHeroOps(), head+" SHA256:fp")); state != "stock" {
			t.Fatalf("state after the rollback = %s", state)
		}
	})
}

func TestHeroDiscoveryFindsOtherAssetTrees(t *testing.T) {
	useHeroTestJournal(t)
	const series, head = "F22", "10.0.0.32"
	// A unit whose hero lives in widgetasset rather than assetDB: searching one
	// tree alone would miss it.
	widget := heroLiveRoot + "/ID5/data/ro/bmw/id6l/widgetasset/Heroes/hero_myvehicle_" + series
	h := &heroHU{firmware: "NBTevo_Y24073J", files: map[string][]byte{}, dirs: map[string]bool{}}
	factory := heroPNG(t, "widget-factory")
	h.files[widget] = factory
	h.files[strings.Replace(widget, heroLiveRoot, heroRepoRoot, 1)] = bytes.Clone(factory)

	prof, err := collectHeroProfile(h)
	if err != nil {
		t.Fatal(err)
	}
	if len(prof.Candidates) != 1 || prof.Candidates[0].Path != widget {
		t.Fatalf("candidates = %+v", prof.Candidates)
	}
	if got := heroSeriesList(prof); len(got) != 1 || got[0] != series {
		t.Fatalf("series list = %v", got)
	}
	result := heroInstallFlow(t, h, head, series, heroPNG(t, "custom"))
	if result.State != heroAwaitingVisible {
		t.Fatalf("state = %s (%s)", result.State, result.Message)
	}
	if !bytes.Equal(h.files[widget+".orig"], factory) {
		t.Fatal("the widgetasset picture was not preserved")
	}
}

func TestHeroPreviewExpiry(t *testing.T) {
	useHeroTestJournal(t)
	const series, head = "F22", "10.0.0.33"
	h := stockHeroHU(t, series)
	preview := performHero(heroRequestFor("preview", "install", series, "upload", heroPNG(t, "custom")), h, head)
	if preview.State != "preview" {
		t.Fatalf("preview: %s %s", preview.State, preview.Message)
	}
	// Age the stored preview past its lifetime, as an installer left open
	// overnight would.
	heroPreviewMu.Lock()
	aged := heroPreviews[preview.Token]
	aged.createdAt = time.Now().Add(-31 * time.Minute)
	heroPreviews[preview.Token] = aged
	heroPreviewMu.Unlock()

	factory := bytes.Clone(h.files[heroTestLiveDir+"hero_myvehicle_"+series])
	result := performHero(request{Hero: "confirm", HeroToken: preview.Token, HeroSeries: series, Fingerprint: "SHA256:fp"}, h, head)
	if !strings.Contains(result.Message, "no longer bound") {
		t.Fatalf("an expired preview was executed: %s %s", result.State, result.Message)
	}
	if !bytes.Equal(h.files[heroTestLiveDir+"hero_myvehicle_"+series], factory) {
		t.Fatal("an expired confirmation mutated the head unit")
	}
}

func TestHeroPrepareReportsEnlargement(t *testing.T) {
	useHeroTestJournal(t)
	// A small subject on a large transparent canvas has to be enlarged to fill
	// the hero frame, which the driver should be told about.
	small := image.NewNRGBA(image.Rect(0, 0, 200, 160))
	for y := 50; y < 110; y++ {
		for x := 50; x < 150; x++ {
			i := small.PixOffset(x, y)
			small.Pix[i+0], small.Pix[i+1], small.Pix[i+2], small.Pix[i+3] = 200, 60, 60, 255
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, small); err != nil {
		t.Fatal(err)
	}
	result := performHeroRequest(request{Hero: "prepare", HeroImage: base64.StdEncoding.EncodeToString(encoded.Bytes())})
	if result.State != "prepared" {
		t.Fatalf("prepare: %s %s", result.State, result.Message)
	}
	if !strings.Contains(result.Message, "enlarged") {
		t.Fatalf("the enlargement was not reported:\n%s", result.Message)
	}
	prepared, err := base64.StdEncoding.DecodeString(result.Data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validateHeroPicture(prepared); err != nil {
		t.Fatalf("the prepared picture does not satisfy the head unit: %v", err)
	}
}
