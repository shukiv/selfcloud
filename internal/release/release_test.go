// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/shukiv/selfcloud/internal/release/releasetest"
)

var (
	amd64Bin = []byte("amd64 client")
	arm64Bin = []byte("arm64 client")
)

func validSums() []byte { return releasetest.Sums(7, amd64Bin, arm64Bin) }

// wantRefused checks that Verify refuses sums with an error that names why.
func wantRefused(t *testing.T, sums, sig []byte, keys []ssh.PublicKey, why string) {
	t.Helper()
	rel, err := Verify(sums, sig, keys)
	if err == nil {
		t.Fatalf("Verify accepted it: %+v", rel)
	}
	if !strings.Contains(err.Error(), why) {
		t.Errorf("Verify error = %q, want it to say %q", err, why)
	}
	if rel != (Release{}) {
		t.Errorf("a refusal returned a release: %+v", rel)
	}
}

func TestVerifyAcceptsAValidSet(t *testing.T) {
	k := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	for _, hash := range []string{"sha512", "sha256"} {
		sums := validSums()
		sig := releasetest.Sign(t, k.Signer, sums, releasetest.Options{Hash: hash})
		rel, err := Verify(sums, sig, []ssh.PublicKey{other.Public, k.Public})
		if err != nil {
			t.Fatalf("%s: Verify: %v", hash, err)
		}
		if want := (Release{Number: 7, Commit: releasetest.Commit}); rel != want {
			t.Errorf("%s: Release = %+v, want %+v", hash, rel, want)
		}
	}
}

func TestVerifySSHSIGReturnsTheKey(t *testing.T) {
	k := releasetest.NewKey(t)
	sig := releasetest.Sign(t, k.Signer, []byte("x"), releasetest.Options{Namespace: "selfcloud-desktop-release"})
	got, err := VerifySSHSIG([]byte("x"), sig, "selfcloud-desktop-release", []ssh.PublicKey{k.Public})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Marshal(), k.Public.Marshal()) {
		t.Error("VerifySSHSIG returned another key")
	}
}

func TestVerifyRefusesSignatureFaults(t *testing.T) {
	k := releasetest.NewKey(t)
	keys := []ssh.PublicKey{k.Public}
	sums := validSums()
	sign := func(o releasetest.Options) []byte { return releasetest.Sign(t, k.Signer, sums, o) }

	t.Run("wrong namespace", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{Namespace: "file"}), keys, "namespace")
	})
	t.Run("the desktop namespace", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{Namespace: "selfcloud-desktop-release"}), keys, "namespace")
	})
	t.Run("unknown key", func(t *testing.T) {
		other := releasetest.NewKey(t)
		wantRefused(t, sums, releasetest.Sign(t, other.Signer, sums, releasetest.Options{}), keys, "does not trust")
	})
	t.Run("no keys", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{}), nil, "no release key")
	})
	t.Run("bad signature", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{BadSignature: true}), keys, "does not match")
	})
	t.Run("one flipped byte in the sums", func(t *testing.T) {
		sig := sign(releasetest.Options{})
		changed := append([]byte{}, sums...)
		changed[len(changed)-30] ^= 1
		wantRefused(t, changed, sig, keys, "does not match")
	})
	t.Run("reserved not empty", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{Reserved: "x"}), keys, "reserved")
	})
	t.Run("hash md5", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{Hash: "md5"}), keys, "hash")
	})
	t.Run("version 2", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{Version: 2}), keys, "version")
	})
	t.Run("trailing bytes after the SSHSIG blob", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{Trailing: []byte{0}}), keys, "malformed")
	})
	t.Run("trailing bytes inside the signature", func(t *testing.T) {
		wantRefused(t, sums, sign(releasetest.Options{SigTrailing: []byte{0}}), keys, "malformed")
	})
	t.Run("truncated armor", func(t *testing.T) {
		sig := sign(releasetest.Options{})
		wantRefused(t, sums, sig[:len(sig)-20], keys, "armor")
	})
	t.Run("truncated body", func(t *testing.T) {
		sig := string(sign(releasetest.Options{}))
		lines := strings.Split(sig, "\n")
		cut := strings.Join(append([]string{lines[0]}, lines[2:]...), "\n")
		if _, err := Verify(sums, []byte(cut), keys); err == nil {
			t.Fatal("a signature with a body line missing was accepted")
		}
	})
	t.Run("a carriage return in the armor", func(t *testing.T) {
		sig := strings.ReplaceAll(string(sign(releasetest.Options{})), "\n", "\r\n")
		if _, err := Verify(sums, []byte(sig), keys); err == nil {
			t.Fatal("a CRLF signature was accepted")
		}
	})
	t.Run("not armored", func(t *testing.T) {
		wantRefused(t, sums, []byte("hello"), keys, "armored")
	})
	t.Run("signature 8193 bytes", func(t *testing.T) {
		sig := sign(releasetest.Options{})
		long := append(append([]byte{}, sig...), bytes.Repeat([]byte("\n"), 8193-len(sig))...)
		wantRefused(t, sums, long, keys, "signature is too long")
	})
	t.Run("sums 4097 bytes", func(t *testing.T) {
		long := append(append([]byte{}, sums...), bytes.Repeat([]byte("x"), 4097-len(sums))...)
		wantRefused(t, long, releasetest.Sign(t, k.Signer, long, releasetest.Options{}), keys, "SHA256SUMS is too long")
	})
}

func TestVerifyRefusesOtherKeyTypes(t *testing.T) {
	sums := validSums()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, priv := range map[string]any{"rsa": rsaKey, "ecdsa": ecKey} {
		t.Run(name, func(t *testing.T) {
			s, err := ssh.NewSignerFromKey(priv)
			if err != nil {
				t.Fatal(err)
			}
			// The signer is trusted, so only the key-type rule can refuse it.
			wantRefused(t, sums, releasetest.Sign(t, s, sums, releasetest.Options{}), []ssh.PublicKey{s.PublicKey()},
				"not ssh-ed25519")
		})
	}
}

func TestVerifyRefusesMalformedSums(t *testing.T) {
	k := releasetest.NewKey(t)
	keys := []ssh.PublicKey{k.Public}
	hA, hB := releasetest.Hash(amd64Bin), releasetest.Hash(arm64Bin)
	lines := hA + "  selfcloud_linux_amd64\n" + hB + "  selfcloud_linux_arm64\n"
	header := func(n string) string {
		return "# selfcloud client release " + n + " commit " + releasetest.Commit + "\n"
	}
	cases := map[string]struct{ sums, why string }{
		"number 0":                {header("0") + lines, "release header"},
		"number 1000000":          {header("1000000") + lines, "release header"},
		"leading zero":            {header("07") + lines, "release header"},
		"not decimal":             {header("x7") + lines, "release header"},
		"plus sign":               {header("+7") + lines, "release header"},
		"upper-case commit":       {"# selfcloud client release 7 commit " + strings.ToUpper(releasetest.Commit) + "\n" + lines, "release header"},
		"short commit":            {"# selfcloud client release 7 commit " + releasetest.Commit[:39] + "\n" + lines, "release header"},
		"a third line":            {header("7") + lines + hA + "  selfcloud_linux_386\n", "three lines"},
		"a duplicate name":        {header("7") + hA + "  selfcloud_linux_amd64\n" + hB + "  selfcloud_linux_amd64\n", "twice"},
		"a CR":                    {strings.ReplaceAll(header("7")+lines, "\n", "\r\n"), "carriage return"},
		"no final newline":        {strings.TrimSuffix(header("7")+lines, "\n"), "newline"},
		"no header":               {lines, "three lines"},
		"one space":               {header("7") + hA + " selfcloud_linux_amd64\n" + hB + "  selfcloud_linux_arm64\n", "not a client checksum"},
		"upper-case hash":         {header("7") + strings.ToUpper(hA) + "  selfcloud_linux_amd64\n" + hB + "  selfcloud_linux_arm64\n", "not a client checksum"},
		"an empty line":           {header("7") + "\n" + lines, "three lines"},
		"binary-mode star":        {header("7") + hA + " *selfcloud_linux_amd64\n" + hB + "  selfcloud_linux_arm64\n", "not a client checksum"},
		"text after the header":   {strings.TrimSuffix(header("7"), "\n") + " x\n" + lines, "release header"},
		"a missing architecture":  {header("7") + hA + "  selfcloud_linux_amd64\n", "three lines"},
		"a header that is a hash": {hA + "  selfcloud_linux_amd64\n" + lines, "release header"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			sums := []byte(c.sums)
			wantRefused(t, sums, releasetest.Sign(t, k.Signer, sums, releasetest.Options{}), keys, c.why)
		})
	}
}

func TestParseSumsEitherOrder(t *testing.T) {
	hA, hB := releasetest.Hash(amd64Bin), releasetest.Hash(arm64Bin)
	sums := "# selfcloud client release 999999 commit " + releasetest.Commit + "\n" +
		hB + "  selfcloud_linux_arm64\n" + hA + "  selfcloud_linux_amd64\n"
	rel, hashes, err := ParseSums([]byte(sums))
	if err != nil {
		t.Fatal(err)
	}
	if rel.Number != 999999 || hashes["selfcloud_linux_amd64"] != hA || hashes["selfcloud_linux_arm64"] != hB {
		t.Errorf("ParseSums = %+v %v", rel, hashes)
	}
}

func TestErrorsDoNotEchoTheInput(t *testing.T) {
	k := releasetest.NewKey(t)
	secret := "\x1b[31mINJECTED"
	sums := []byte("# selfcloud client release 7 commit " + secret + "\n")
	_, err := Verify(sums, releasetest.Sign(t, k.Signer, sums, releasetest.Options{}), []ssh.PublicKey{k.Public})
	if err == nil || strings.Contains(err.Error(), "INJECTED") || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("error = %q", err)
	}
	_, err = ParseKeys([]byte("ssh-ed25519 " + secret + "\n"))
	if err == nil || strings.Contains(err.Error(), "INJECTED") {
		t.Errorf("ParseKeys error = %q", err)
	}
}

func TestParseKeys(t *testing.T) {
	a, b := releasetest.NewKey(t), releasetest.NewKey(t)
	t.Run("comments and blank lines", func(t *testing.T) {
		in := "# release keys\n\n" + a.Line() + "   \n# backup\n" + strings.TrimSuffix(b.Line(), "\n") + " backup key\n"
		keys, err := ParseKeys([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) != 2 || !bytes.Equal(keys[0].Marshal(), a.Public.Marshal()) ||
			!bytes.Equal(keys[1].Marshal(), b.Public.Marshal()) {
			t.Errorf("keys = %v", keys)
		}
	})
	t.Run("none", func(t *testing.T) {
		keys, err := ParseKeys([]byte("# nothing yet\n"))
		if err != nil || len(keys) != 0 {
			t.Errorf("keys = %v, err = %v", keys, err)
		}
	})
	t.Run("rsa refused", func(t *testing.T) {
		rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		s, err := ssh.NewSignerFromKey(rsaKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseKeys(ssh.MarshalAuthorizedKey(s.PublicKey())); err == nil {
			t.Error("an rsa key was accepted")
		}
	})
	t.Run("17 keys refused", func(t *testing.T) {
		var in strings.Builder
		for i := 0; i < 16; i++ {
			in.WriteString(releasetest.NewKey(t).Line())
		}
		if keys, err := ParseKeys([]byte(in.String())); err != nil || len(keys) != 16 {
			t.Fatalf("16 keys: %d, %v", len(keys), err)
		}
		in.WriteString(releasetest.NewKey(t).Line())
		if _, err := ParseKeys([]byte(in.String())); err == nil {
			t.Error("17 keys were accepted")
		}
	})
	t.Run("garbage refused", func(t *testing.T) {
		for _, in := range []string{
			"hello\n",
			"ssh-ed25519 AAAA\n",
			"ssh-ed25519 " + base64.StdEncoding.EncodeToString([]byte("not a key")) + "\n",
			"cert-authority " + a.Line(),
			"command=\"x\" " + a.Line(),
		} {
			if _, err := ParseKeys([]byte(in)); err == nil {
				t.Errorf("ParseKeys(%q) was accepted", in)
			}
		}
	})
}

// TestInteropWithSSHKeygen signs with the real ssh-keygen and checks that this package and ssh-keygen agree.
func TestInteropWithSSHKeygen(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("no ssh-keygen on this machine")
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "k")
	run := func(stdin []byte, args ...string) ([]byte, error) {
		cmd := exec.Command(keygen, args...)
		cmd.Dir = dir
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		return cmd.CombinedOutput()
	}
	if out, err := run(nil, "-q", "-t", "ed25519", "-N", "", "-C", "test release key", "-f", keyFile); err != nil {
		t.Fatalf("ssh-keygen -t ed25519: %v\n%s", err, out)
	}
	pubLine, err := os.ReadFile(keyFile + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ParseKeys(pubLine)
	if err != nil || len(keys) != 1 {
		t.Fatalf("ParseKeys(%q) = %v, %v", pubLine, keys, err)
	}
	sums := validSums()
	sumsFile := filepath.Join(dir, "SHA256SUMS")
	if err := os.WriteFile(sumsFile, sums, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(nil, "-Y", "sign", "-f", keyFile, "-n", ClientNamespace, sumsFile); err != nil {
		t.Fatalf("ssh-keygen -Y sign: %v\n%s", err, out)
	}
	sig, err := os.ReadFile(sumsFile + ".sig")
	if err != nil {
		t.Fatal(err)
	}
	rel, err := Verify(sums, sig, keys)
	if err != nil {
		t.Fatalf("Verify refused ssh-keygen's signature: %v", err)
	}
	if rel.Number != 7 || rel.Commit != releasetest.Commit {
		t.Errorf("Release = %+v", rel)
	}

	signers := filepath.Join(dir, "allowed_signers")
	if err := os.WriteFile(signers, []byte("selfcloud-release "+string(pubLine)), 0o600); err != nil {
		t.Fatal(err)
	}
	keygenVerify := func(message []byte) error {
		_, err := run(message, "-Y", "verify", "-f", signers, "-I", "selfcloud-release", "-n", ClientNamespace,
			"-s", sumsFile+".sig")
		return err
	}
	if err := keygenVerify(sums); err != nil {
		t.Fatalf("ssh-keygen -Y verify refused its own signature: %v", err)
	}
	changed := append([]byte{}, sums...)
	changed[len(changed)-30] ^= 1
	_, ourErr := Verify(changed, sig, keys)
	theirErr := keygenVerify(changed)
	if ourErr == nil || theirErr == nil {
		t.Errorf("a changed sums file: Verify error %v, ssh-keygen error %v; both must refuse", ourErr, theirErr)
	}

	// And ssh-keygen accepts what the test signer writes, so the two signers agree too.
	key := releasetest.NewKey(t)
	ourSig := releasetest.Sign(t, key.Signer, sums, releasetest.Options{})
	if err := os.WriteFile(sumsFile+".sig", ourSig, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(signers, []byte("selfcloud-release "+key.Line()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := keygenVerify(sums); err != nil {
		t.Errorf("ssh-keygen -Y verify refused the test signer's signature: %v", err)
	}
}
