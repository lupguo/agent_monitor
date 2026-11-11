// Package launchd embeds the launchd agent plist template.
package launchd

import _ "embed"

// PlistTemplate is a text/template rendered with Label, Binary, Config and
// Log fields and an "xml" escaping function.
//
//go:embed com.lupguo.agent-monitor.plist.tmpl
var PlistTemplate string
