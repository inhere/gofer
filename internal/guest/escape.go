package guest

import "regexp"

// harnessTagRe matches the opening or closing of any tag of the gofer harness family
// (<gofer-mail …>, </gofer-mail>, <gofer-mail-wake/>, …), in any case.
var harnessTagRe = regexp.MustCompile(`(?i)<(/?)gofer-`)

// EscapeTags neutralises the harness tags in text a visitor chose (a name, an excerpt, an
// attachment name): the leading '<' of every `<gofer-` / `</gofer-` becomes `&lt;`, so the text
// can never open or close a tag the harness would recognise. The mailbox cannot do this (it does
// not know which words came from a visitor), so the wake body is built with it here.
func EscapeTags(s string) string {
	return harnessTagRe.ReplaceAllStringFunc(s, func(m string) string { return "&lt;" + m[1:] })
}
