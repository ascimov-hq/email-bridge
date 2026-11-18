package main

import (
	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"

	"github.com/ascimov-hq/email/pkg/connector"
)

var (
	Tag       = "unknown"
	Commit    = "unknown"
	BuildTime = "unknown"
)

var m = mxmain.BridgeMain{
	Name:        "email-bridge",
	URL:         "https://github.com/ascimov-hq/email",
	Description: "A Matrix-Email puppeting bridge.",
	Version:     "26.11",
	SemCalVer:   true,
	Connector:   &connector.EmailConnector{},
}

func main() {
	m.InitVersion(Tag, Commit, BuildTime)
	m.Run()
}
