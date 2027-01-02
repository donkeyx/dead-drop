package server

import (
	"encoding/xml"
	"html/template"
	"strings"
)

// indexNowKey is public by design: IndexNow fetches /<key>.txt to check we own the host.
const indexNowKey = "613509774c6b56c755d1b956aca95218"

// Search, AI search/answer and AI training crawlers are all welcome on the
// public pages. A crawler only follows the most specific group that names it,
// so each named group repeats the private paths.
var crawlers = []string{
	"Googlebot", "Bingbot", "OAI-SearchBot", "ChatGPT-User",
	"PerplexityBot", "Perplexity-User", "Claude-SearchBot", "Claude-User",
	"Applebot", "DuckDuckBot",
	"GPTBot", "ClaudeBot", "Google-Extended", "CCBot", "Applebot-Extended",
}

// robotsTxt allows every crawler on the public pages, signals yes to search,
// ai-input and ai-train, and keeps private path prefixes away from all of them.
func robotsTxt(base string, private []string) string {
	var b strings.Builder
	b.WriteString("# search, AI search and AI training crawlers are welcome on the public pages.\n")
	b.WriteString("Content-Signal: search=yes, ai-input=yes, ai-train=yes\n\n")
	for _, agents := range [][]string{{"*"}, crawlers} {
		for _, a := range agents {
			b.WriteString("User-agent: " + a + "\n")
		}
		b.WriteString("Allow: /\n")
		for _, p := range private {
			b.WriteString("Disallow: " + p + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("Sitemap: " + base + "/sitemap.xml\n")
	return b.String()
}

var dropDisallow = []string{"/s/", "/api/"}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

const llmsTxt = `# dead-drop

> dead-drop is a one-off drop for a secret or a small file. Your browser (or the CLI) encrypts it before upload, so the server only ever stores ciphertext. The key lives in the URL fragment after the #, which browsers never send to the server. Burn-after-read is on by default, and unused drops expire (24 hours by default).

Handy when a password manager share isn't an option: an API token, a private key, a small kubeconfig, or moving a secret between your own devices.

Opening a drop link (/s/<id>) only shows the "Open drop" page. Nothing is downloaded or burned until someone clicks "Open encrypted drop". Drop links are noindex.

## Pages

- [dead-drop](%s/): leave a drop
- [How it works](%s/about): the protocol, the CLI, and running your own instance
- [Source](https://github.com/donkeyx/dead-drop): public source, Docker and Helm

## Files

- [Sitemap](%s/sitemap.xml)
- [robots.txt](%s/robots.txt)
`

// faqJSON is the FAQPage markup for the questions shown under the form on /.
// Keep it in step with the visible FAQ in uiShell.
const faqJSON = template.JS(`{"@context":"https://schema.org","@type":"FAQPage","mainEntity":[{"@type":"Question","name":"Can the operator read my secret?","acceptedAnswer":{"@type":"Answer","text":"No. It's encrypted in your browser before upload, so the server only ever stores ciphertext. The key sits after the # in the link, and browsers never send that part to the server."}},{"@type":"Question","name":"How long does a drop last?","acceptedAnswer":{"@type":"Answer","text":"You pick 1 hour, 24 hours (the default) or 7 days. Unused drops are deleted after that."}},{"@type":"Question","name":"What does burn after reading do?","acceptedAnswer":{"@type":"Answer","text":"It's on by default. The first download deletes the drop, even if decryption fails. Opening the link only shows the Open drop page, so a link preview in Slack or iMessage doesn't burn it. It goes when someone clicks Open encrypted drop."}},{"@type":"Question","name":"How big can a drop be?","acceptedAnswer":{"@type":"Answer","text":"Up to 16 MiB, a secret message or a small file."}},{"@type":"Question","name":"Is it open source? Can I self-host?","acceptedAnswer":{"@type":"Answer","text":"Yes. The source is at github.com/donkeyx/dead-drop, and you can run your own with the Docker image or the Helm chart."}},{"@type":"Question","name":"How is it different from Privnote, OneTimeSecret or Bitwarden Send?","acceptedAnswer":{"@type":"Answer","text":"Same basic idea as Privnote and OneTimeSecret: a self-destructing message behind a one-time link. Bitwarden Send does this too if you already use Bitwarden. dead-drop also takes small files, does an end-to-end encrypted file share in the browser, and you can check the code or host it yourself."}}]}`)
