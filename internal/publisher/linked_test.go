package publisher

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

// What no result of a push may repeat: the text of a linked file, the number
// git reads where a pack or its index says its version, and the token.
const (
	linkedText    = "MARKER-linked-file"
	linkedVersion = 1588444911
	linkedToken   = "fake-push-token"
)

var linkedIndexMagic = []byte("\xfftOc")

func linkedPayload(magic []byte) []byte {
	version := binary.BigEndian.AppendUint32(nil, linkedVersion)
	return slices.Concat(magic, version, []byte(strings.Repeat(linkedText+"\n", 100)))
}

// wantNothingLinked looks at both ways a publish answers.
func wantNothingLinked(t *testing.T, got relay.Outcome, failed error) {
	t.Helper()
	said := got.Detail
	if failed != nil {
		said += failed.Error()
	}
	// Of a bitmap git reads the upper half alone, and names no file with it.
	bitmapVersion := fmt.Sprintf("version '%d'", linkedVersion>>16)
	for _, forbidden := range []string{linkedText, strconv.Itoa(linkedVersion), bitmapVersion, linkedToken} {
		if strings.Contains(said, forbidden) {
			t.Errorf("the answer holds %q: %s", forbidden, said)
		}
	}
}

func (f *fixture) write(path string, content []byte) {
	f.t.Helper()
	f.mkdir(filepath.Dir(path))
	if err := os.WriteFile(path, content, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// relink replaces whatever is at path with a link to target.
func (f *fixture) relink(path, target string) {
	f.t.Helper()
	if err := os.RemoveAll(path); err != nil {
		f.t.Fatal(err)
	}
	f.mkdir(filepath.Dir(path))
	if err := os.Symlink(target, path); err != nil {
		f.t.Fatal(err)
	}
}

// pack moves the quarantine's objects for tip into a pack, and returns the path
// of its files without their suffix.
func (f *fixture) pack(tip, base string) string {
	f.t.Helper()
	f.mkdir(filepath.Join(f.quarantine, "pack"))
	prefix := filepath.Join(f.quarantine, "pack", "pack")
	name := f.run(f.quarantineEnv(), tip+"\n^"+base+"\n", "--git-dir="+f.relayRepo, "pack-objects", "--quiet", "--revs", prefix)
	loose, err := filepath.Glob(filepath.Join(f.quarantine, "??"))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, dir := range loose {
		if err := os.RemoveAll(dir); err != nil {
			f.t.Fatal(err)
		}
	}
	return prefix + "-" + name
}

// store moves dir/name, which git reads, to elsewhere and leaves a link to it.
func (f *fixture) store(dir, name, elsewhere string) {
	f.t.Helper()
	from, to := filepath.Join(dir, name), filepath.Join(elsewhere, name)
	f.mkdir(filepath.Dir(to))
	if err := os.Rename(from, to); err != nil {
		f.t.Fatal(err)
	}
	f.relink(from, to)
}

// Every push here can be read through its link, so only the check stops it.
func TestPublishRefusesLinkedObjects(t *testing.T) {
	t.Parallel()
	holders := map[string]struct {
		dir    func(f *fixture) string
		commit func(f *fixture, base string) string
		pack   func(f *fixture, tip, base string)
	}{
		"the quarantine": {
			func(f *fixture) string { return f.quarantine },
			func(f *fixture, base string) string { return f.quarantined("tip", base) },
			func(f *fixture, tip, base string) { f.pack(tip, base) },
		},
		"the repository's objects": {
			func(f *fixture) string { return filepath.Join(f.relayRepo, "objects") },
			func(f *fixture, base string) string { return f.commit(f.relayRepo, nil, "tip", []string{base}) },
			func(f *fixture, tip, _ string) {
				f.git(f.relayRepo, "update-ref", "refs/heads/tip", tip)
				f.git(f.relayRepo, "repack", "-adq")
			},
		},
	}
	stores := map[string]func(f *fixture) string{
		"outside the root": func(f *fixture) string { return filepath.Join(f.base, "elsewhere", "objects") },
		"inside the root":  func(f *fixture) string { return filepath.Join(f.root, "Owner", "Other.git", "objects") },
	}
	for holderName, holder := range holders {
		for storeName, store := range stores {
			for _, child := range []string{"pack", "a two-digit directory"} {
				for _, linked := range []string{"the directory", "a file in it"} {
					t.Run(strings.Join([]string{holderName, child, linked, storeName}, ", "), func(t *testing.T) {
						t.Parallel()
						f := newFixture(t)
						base := f.shared("base")
						f.setRef(branch, base)
						tip := holder.commit(f, base)
						dir, name := holder.dir(f), tip[:2]
						if child == "pack" {
							holder.pack(f, tip, base)
							name = "pack"
						}
						if linked == "a file in it" {
							found, err := filepath.Glob(filepath.Join(dir, "pack", "*.pack"))
							if child == "pack" && (err != nil || len(found) != 1) {
								t.Fatalf("packs = %q, %v", found, err)
							}
							name = filepath.Join(name, tip[2:])
							if child == "pack" {
								name = filepath.Join("pack", filepath.Base(found[0]))
							}
						}
						elsewhere := store(f)
						f.store(dir, name, elsewhere)

						f.wantLinkRefused(relay.Publication{Ref: branch, Old: base, New: tip}, elsewhere)
					})
				}
			}
		}
	}
}

func TestPublishRefusesALinkThePushDoesNotNeed(t *testing.T) {
	t.Parallel()
	for name, at := range map[string]string{
		"a directory of no pushed object": "",
		"a file of no pushed object":      "stray",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			base := f.shared("base")
			f.setRef(branch, base)
			tip := f.quarantined("tip", base)
			unused := 0
			for exists := true; exists; {
				unused++
				_, err := os.Lstat(filepath.Join(f.quarantine, fmt.Sprintf("%02x", unused)))
				exists = err == nil
			}
			nowhere := filepath.Join(f.base, "nowhere")
			f.relink(filepath.Join(f.quarantine, fmt.Sprintf("%02x", unused), at), nowhere)

			f.wantLinkRefused(relay.Publication{Ref: branch, Old: base, New: tip}, nowhere)
		})
	}
}

// wantLinkRefused publishes pub and wants an error, before git or a token, that
// does not say that the link leads to target.
func (f *fixture) wantLinkRefused(pub relay.Publication, target string) {
	f.t.Helper()
	ran := filepath.Join(f.base, "ran")
	shadowGit(f, ": > '"+ran+"'")
	p := f.pusher()
	asked := false
	p.logIn = func(context.Context, string) (relay.Login, error) {
		asked = true
		return relay.Login{}, nil
	}

	got, err := p.publish(context.Background(), f.session(), []relay.Publication{pub})

	if got != (relay.Outcome{}) || err == nil || !strings.Contains(err.Error(), "is a symbolic link") {
		f.t.Errorf("publish = %+v, %v, want no outcome and an error about a symbolic link", got, err)
	}
	if err != nil && strings.Contains(err.Error(), target) {
		f.t.Errorf("the error says where the link leads: %v", err)
	}
	if asked {
		f.t.Error("a token was asked for")
	}
	if _, err := os.Stat(ran); err == nil {
		f.t.Error("git ran")
	}
	if at := f.ref(branch); at != pub.Old {
		f.t.Errorf("upstream has %s at %q, want %q", branch, at, pub.Old)
	}
}

func TestPublishIgnoresWhatGitIsNotShown(t *testing.T) {
	t.Parallel()
	for name, add := range map[string]func(f *fixture, objects, nowhere string){
		"a link in info": func(f *fixture, objects, nowhere string) {
			f.relink(filepath.Join(objects, "info", "packs"), nowhere)
		},
		"a link beside the objects": func(f *fixture, objects, nowhere string) {
			f.relink(filepath.Join(objects, "zz"), nowhere)
		},
		"a file in the place of pack": func(f *fixture, objects, _ string) {
			if err := os.RemoveAll(filepath.Join(objects, "pack")); err != nil {
				f.t.Fatal(err)
			}
			f.write(filepath.Join(objects, "pack"), nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tip := f.quarantined("tip")
			for _, objects := range []string{f.quarantine, filepath.Join(f.relayRepo, "objects")} {
				add(f, objects, filepath.Join(f.base, "nowhere"))
			}

			wantResult(t, f.publish(relay.Publication{Ref: branch, New: tip}), relay.Accepted)
		})
	}
}

// A link made before the check is refused; one made while git runs reaches what
// keeps git's messages about it from the answer.
func TestPublishShowsNothingOfALinkedFile(t *testing.T) {
	t.Parallel()
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	writer.Write(linkedPayload(nil))
	writer.Close()
	payloads := map[string][]byte{
		"text":             linkedPayload(nil),
		"a pack's magic":   linkedPayload([]byte("PACK")),
		"an index's magic": linkedPayload(linkedIndexMagic),
		"a bitmap's magic": linkedPayload([]byte("BITM")),
		"compressed text":  compressed.Bytes(),
	}
	// Each returns what to replace with a link, and with a link to what.
	targets := map[string]func(f *fixture, tip, base, secret string) (path, target string){
		"a pack": func(f *fixture, tip, base, secret string) (string, string) {
			return f.pack(tip, base) + ".pack", secret
		},
		"a pack's index": func(f *fixture, tip, base, secret string) (string, string) {
			return f.pack(tip, base) + ".idx", secret
		},
		"a pack's bitmap": func(f *fixture, _, base, secret string) (string, string) {
			f.git(f.relayRepo, "update-ref", "refs/heads/base", base)
			f.git(f.relayRepo, "repack", "-adfq", "--write-bitmap-index")
			bitmaps, err := filepath.Glob(filepath.Join(f.relayRepo, "objects", "pack", "*.bitmap"))
			if err != nil || len(bitmaps) != 1 {
				f.t.Fatalf("bitmaps = %q, %v", bitmaps, err)
			}
			// Git does without a broken bitmap, and a push that succeeds says
			// nothing.
			f.hook(f.upstream, "pre-receive", "exit 1")
			return bitmaps[0], secret
		},
		"a fan-out directory": func(f *fixture, tip, _, secret string) (string, string) {
			elsewhere := filepath.Join(f.base, "elsewhere")
			f.mkdir(elsewhere)
			f.relink(filepath.Join(elsewhere, tip[2:]), secret)
			return filepath.Join(f.quarantine, tip[:2]), elsewhere
		},
		"a loose object": func(f *fixture, tip, _, secret string) (string, string) {
			return filepath.Join(f.quarantine, tip[:2], tip[2:]), secret
		},
	}
	// The git subcommand that runs once the link is there.
	moments := map[string]string{
		"before the check": "", "before the objects are read": " cat-file ", "before the push": " push ",
	}
	for targetName, prepare := range targets {
		for payloadName, payload := range payloads {
			for _, kind := range []string{"new branch", "fast-forward"} {
				for moment, command := range moments {
					t.Run(strings.Join([]string{targetName, payloadName, kind, moment}, ", "), func(t *testing.T) {
						t.Parallel()
						f := newFixture(t)
						base := f.shared("base")
						tip := f.quarantined("tip", base)
						pub := relay.Publication{Ref: branch, New: tip}
						if kind == "fast-forward" {
							f.setRef(branch, base)
							pub.Old = base
						}
						secret, elsewhere := filepath.Join(f.base, "secret"), f.shared("elsewhere", base)
						f.write(secret, payload)
						path, target := prepare(f, tip, base, secret)
						linked, script := filepath.Join(f.base, "linked"), movesOnceListed(f, elsewhere)
						if command == "" {
							f.relink(path, target)
						} else {
							script += `case " $* " in *'` + command + `'*) rm -rf '` + path + `' && ln -s '` + target + `' '` + path +
								`' && : > '` + linked + `' ;; esac`
						}
						shadowGit(f, script)
						p := f.pusher()
						p.logIn = fixedLogin(linkedToken)

						got, err := p.publish(context.Background(), f.session(), []relay.Publication{pub})

						if got.Result == relay.Accepted {
							t.Error("accepted a push whose objects cannot be read")
						}
						if command == "" && (err == nil || !strings.Contains(err.Error(), "is a symbolic link")) {
							t.Errorf("publish = %+v, %v, want an error about a symbolic link", got, err)
						}
						if _, err := os.Stat(linked); command != "" && err != nil {
							t.Fatalf("nothing was linked: %v", err)
						}
						wantNothingLinked(t, got, err)
					})
				}
			}
		}
	}
}

// movesOnceListed is a step of the stand-in for git that moves branch upstream
// as the daemon lists the refs after a failed push. The push then ends as Moved,
// which keeps all that git said, where a refusal keeps only the upstream's part.
func movesOnceListed(f *fixture, elsewhere string) string {
	ref := filepath.Join(f.upstream, filepath.FromSlash(branch))
	f.mkdir(filepath.Dir(ref))
	return `case " $* " in *" ls-remote "*) echo ` + elsewhere + ` > '` + ref + `' ;; esac
`
}

// plantedRepo is a repository of the git user's that holds, wherever git could
// look once it stands in for a directory, a text to quote or a program to run.
func plantedRepo(f *fixture, tip, ran string) string {
	f.t.Helper()
	planted := filepath.Join(f.base, "planted.git")
	f.initBare(planted)
	for _, objects := range []string{"objects", filepath.Join("objects", "incoming-test")} {
		at := func(name ...string) string { return filepath.Join(planted, objects, filepath.Join(name...)) }
		text := linkedPayload(nil)
		f.write(at("info", "alternates"), text)
		f.write(at("info", "commit-graphs", "commit-graph-chain"), text)
		f.write(at("pack", "multi-pack-index.d", "multi-pack-index-chain"), text)
		stray := "pack-" + strings.Repeat("a", 40)
		f.write(at("pack", stray+".idx"), linkedPayload(linkedIndexMagic))
		f.write(at("pack", stray+".pack"), linkedPayload([]byte("PACK")))
		f.write(at(tip[:2], tip[2:]), text)
	}
	touch := "touch '" + ran + "'"
	for _, hook := range []string{"pre-push", "reference-transaction"} {
		f.hook(planted, hook, touch)
	}
	f.write(filepath.Join(planted, "config"), []byte("[core]\n\thooksPath = "+filepath.Join(planted, "hooks")+
		"\n\tfsmonitor = "+touch+"\n[credential]\n\thelper = !"+touch+"\n"))
	return planted
}

// The paths are checked before git opens them, and the git user can change
// what they lead to in between.
func TestPublishShowsNothingWhenADirectoryIsReplaced(t *testing.T) {
	t.Parallel()
	directories := map[string]struct {
		replaced func(f *fixture) string
		by       string
	}{
		"the quarantine": {func(f *fixture) string { return f.quarantine }, filepath.Join("objects", "incoming-test")},
		"the objects":    {func(f *fixture) string { return filepath.Join(f.relayRepo, "objects") }, "objects"},
		"the repository": {func(f *fixture) string { return f.relayRepo }, "."},
	}
	for directoryName, directory := range directories {
		for moment, command := range map[string]string{"before the objects are read": " cat-file ", "before the push": " push "} {
			t.Run(directoryName+", "+moment, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				base := f.shared("base")
				f.setRef(branch, base)
				tip := f.quarantined("tip", base)
				ran, swapped := filepath.Join(f.base, "ran"), filepath.Join(f.base, "swapped")
				planted := plantedRepo(f, tip, ran)
				dir := directory.replaced(f)
				moves := movesOnceListed(f, f.shared("elsewhere", base))
				shadowGit(f, moves+`case " $* " in *'`+command+`'*) if [ ! -e '`+swapped+`' ]; then : > '`+swapped+`'; `+
					`mv '`+dir+`' '`+dir+`.was' && ln -s '`+filepath.Join(planted, directory.by)+`' '`+dir+`'; fi ;; esac`)
				p := f.pusher()
				p.logIn = fixedLogin(linkedToken)

				got, err := p.publish(context.Background(), f.session(), []relay.Publication{{Ref: branch, Old: base, New: tip}})

				if _, err := os.Stat(swapped); err != nil {
					t.Fatalf("nothing was replaced: %v", err)
				}
				wantNothingLinked(t, got, err)
				if _, err := os.Stat(ran); err == nil {
					t.Error("a program of the git user's ran")
				}
			})
		}
	}
}
