// SPDX-License-Identifier: Apache-2.0

package mailhtml

import (
	"strings"
	"testing"
)

func TestSanitizeHTML(t *testing.T) {
	for source, want := range map[string]string{
		"": "", "  <p><br></p><img src=x>": "",
		"Hi": "Hi",
		`<p class=a style="color:red" onclick="x()" id=b>Hi <b>there</b></p>`:        `<p>Hi <b>there</b></p>`,
		`<p>1 &lt; 2 &amp; <script>x()</script><style>p{}</style>3</p>`:              `<p>1 &lt; 2 &amp; 3</p>`,
		`<iframe src="https://x.example">in</iframe><p>a</p><!-- c -->`:              `<p>a</p>`,
		`<svg><p>x</p><style><img src=x onerror=x()></style></svg>b`:                 `<p>x</p><img>b`,
		`<a href="javascript:x()">a</a> <a href="JaVa&#10;Script:x()">b</a>`:         `a b`,
		`<a href="data:text/html,x">a</a><a href="//x.example">b</a><a href=/c>c`:    `abc`,
		`<a href="https://user@x.example">a</a>`:                                     `a`,
		`<a href="https://x.example/?a=1&b=2" target=_blank onfocus=x()>a</a>`:       `<a href="https://x.example/?a=1&amp;b=2">a</a>`,
		`<a href=" mailto:kim@example.org ">Kim</a>`:                                 `<a href="mailto:kim@example.org">Kim</a>`,
		"<ul>\n<li>a</li>\n<li><u>b</u></li>\n</ul>":                                 `<ul><li>a</li><li><u>b</u></li></ul>`,
		`<h1>a</h1><h5>b</h5><section>c</section><font color=red>d</font>`:           `<h1>a</h1><div>b</div><div>c</div>d`,
		"<pre>\n\n a\n  b</pre><blockquote><code>c</code></blockquote>":              "<pre>\n\n a\n  b</pre><blockquote><code>c</code></blockquote>",
		`<p>a<span style="display:none">secret</span></p>`:                           `<p>a</p>`,
		`<table><tr><td>a</td><td>b</td></tr></table>`:                               `<div><div>a b </div></div>`,
		`<noscript><p title="</noscript><img src=x onerror=x()>">a</noscript>b`:      `b`,
		`<math><mtext><table><mglyph><style><!--</style><img onerror=x()>`:           ``,
		`<form action="https://x.example"><input value=x><button>Go</button></form>`: `<div>Go</div>`,
	} {
		got, err := Reader{}.SanitizeHTML(source)
		if strings.Contains(source, "<svg>") || strings.Contains(source, "<noscript>") {
			if err != nil || strings.Contains(got, "onerror") || strings.Contains(got, "<img") || !strings.HasSuffix(got, "b") {
				t.Errorf("%s:\n got %s, %v", source, got, err)
			}
		} else if err != nil || got != want {
			t.Errorf("%s:\n got %s, %v\nwant %s", source, got, err, want)
		}
		if again, err := (Reader{}).SanitizeHTML(got); err != nil || again != got {
			t.Errorf("%s: again it is\n%s, not\n%s", source, again, got)
		}
	}
	if _, err := (Reader{}).SanitizeHTML(strings.Repeat("<div>", 5000) + "a"); err == nil {
		t.Error("nesting has no limit")
	}
}
