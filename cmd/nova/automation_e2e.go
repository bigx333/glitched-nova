//go:build e2e && !android && !ios

package main

// Importing plugins/automation registers an init hook that serves MyGo's native
// UI automation protocol on the Unix socket named by MYGO_AUTOMATION when set.
// Production release builds (`mygo build`, which set -tags mygo_noinspector)
// compile it out automatically.
import _ "github.com/egoist/mygo/plugins/automation"
