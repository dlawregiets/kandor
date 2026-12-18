package app

import (
	"os"
	"testing"

	"github.com/dlawregiets/kandor/internal/serve"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == serve.Arg {
		os.Exit(serve.Main())
	}
	os.Exit(m.Run())
}
