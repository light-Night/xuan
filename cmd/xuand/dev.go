//go:build !web

package main

import "os"

// The development build doesn't require generated frontend files.
var web = os.DirFS("apps/web/dist")
