// cmd/fakeupstream/main.go — фейковый llama-server (§14.3) и поддельный сервер Strata (§15.2).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/strigov/strigov-locallm/internal/fakeupstream"
)

func main() {
	if marker := os.Getenv(fakeupstream.SpawnFirstEnv); marker != "" { // J6: первая инструкция main
		if err := fakeupstream.SpawnFirst(marker); err != nil {
			fmt.Fprintln(os.Stderr, "fakeupstream: spawn-first:", err)
			os.Exit(2)
		}
	}
	if len(os.Args) > 1 && os.Args[1] == fakeupstream.ChildWaitFlag {
		fakeupstream.WaitForever()
		return
	}
	c, err := fakeupstream.ParseFlags(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		os.Exit(2)
	}
	if !c.StrataMode {
		c.Options.RequestLog = os.Getenv(fakeupstream.RequestsEnv)
		if rec := os.Getenv(fakeupstream.RecordEnv); rec != "" { // режим llama: запись запуска (п. 14 F2)
			if err := fakeupstream.Record(rec, os.Args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, "fakeupstream: record:", err)
				os.Exit(2)
			}
		}
	}
	if err := fakeupstream.Run(context.Background(), c, os.Stdout, os.Stderr, os.Exit); err != nil {
		fmt.Fprintln(os.Stderr, "fakeupstream:", err)
		os.Exit(1)
	}
}
