package web

import (
	"strings"
	"testing"
)

func TestLinkifyHTML(t *testing.T) {
	got := linkifyHTML("Ruang A & https://meet.example.com/a?b=1&c=2, lantai 3")
	for _, want := range []string{
		"Ruang A &amp; <a ", `href="https://meet.example.com/a?b=1&amp;c=2"`, `rel="noopener noreferrer"`, "</a>, lantai 3",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	for _, plain := range []string{"", "Gedung Inpartner Lt. 3", "javascript:alert(1)", "https://"} {
		if got := linkifyHTML(plain); strings.Contains(got, "<a ") {
			t.Errorf("%q must not become a link: %s", plain, got)
		}
	}
	unsafe := linkifyHTML(`<script>x</script> https://a.example/"onmouseover="x`)
	if strings.Contains(unsafe, "<script>") || strings.Contains(unsafe, `"onmouseover`) {
		t.Errorf("markup must be escaped: %s", unsafe)
	}
}
