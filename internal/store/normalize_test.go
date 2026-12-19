package store

import "testing"

func TestNormalizedHash_SameCodeDifferentLiterals(t *testing.T) {
	a := `curl -fsS "https://a.example.com/x?id=12" -o /tmp/a.json --max-time 30` + "\n# fetch a"
	b := `curl -fsS "https://b.example.org/y?id=99" -o /var/b.json --max-time 45` + "\r\n// other comment"
	ha, oka := NormalizedHash(a)
	hb, okb := NormalizedHash(b)
	if !oka || !okb {
		t.Fatalf("both should be long enough: %q / %q", NormalizeCode(a), NormalizeCode(b))
	}
	if ha != hb {
		t.Fatalf("literals-only differences must normalize equal:\n%q\n%q", NormalizeCode(a), NormalizeCode(b))
	}
}

func TestNormalizedHash_DifferentLogicDiffers(t *testing.T) {
	a := `tar -czf "/tmp/a.tgz" /data && echo archived 5 files`
	b := `zip -r "/tmp/a.zip" /data && echo archived 5 files`
	ha, _ := NormalizedHash(a)
	hb, _ := NormalizedHash(b)
	if ha == hb {
		t.Fatalf("different commands must not collide: %q", NormalizeCode(a))
	}
}

func TestNormalizedHash_ShortIsNotComparable(t *testing.T) {
	if _, ok := NormalizedHash("echo 1"); ok {
		t.Fatal("very short bodies must not be comparable")
	}
}

func TestNormalizeCode_KeepsSVArgVariables(t *testing.T) {
	got := NormalizeCode(`cp "$SV_ARG_src" "$SV_ARG_dest"`)
	want := `cp "<s>" "<s>"`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
