package web

import (
	"html"
	"net/url"
	"regexp"
	"strings"

	"github.com/a-h/templ"
)

var webAddress = regexp.MustCompile(`https?://[^\s<>"']+`)

// LinkifyText renders plain text with its http(s) addresses clickable. All
// other text, including any markup typed by a user, is escaped.
func LinkifyText(text string) templ.Component {
	return templ.Raw(linkifyHTML(text))
}

func linkifyHTML(text string) string {
	var out strings.Builder
	last := 0
	for _, m := range webAddress.FindAllStringIndex(text, -1) {
		// Punctuation that ends the sentence is not part of the address.
		address := strings.TrimRight(text[m[0]:m[1]], ".,;:!?)")
		if u, err := url.Parse(address); err != nil || u.Host == "" {
			continue
		}
		out.WriteString(html.EscapeString(text[last:m[0]]))
		escaped := html.EscapeString(address)
		out.WriteString(`<a href="` + escaped + `" target="_blank" rel="noopener noreferrer" class="font-semibold text-inp-blue hover:text-inp-blue-dark underline underline-offset-2 break-all">` + escaped + `</a>`)
		last = m[0] + len(address)
	}
	out.WriteString(html.EscapeString(text[last:]))
	return out.String()
}
