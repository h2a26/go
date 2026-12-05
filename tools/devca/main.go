// Command devca creates the local CA and the services' certificates in data/certs
// (ADR-0017, `make certs`). Existing files are kept, so identities stay stable; -force
// reissues everything. Local only: the CA key never leaves the laptop.
//
//	go run ./tools/devca [-dir data/certs] [-force] [name ...]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/h2a26/go/internal/devca"
)

func main() {
	dir := flag.String("dir", "data/certs", "output directory")
	force := flag.Bool("force", false, "reissue the CA and every certificate")
	flag.Parse()
	names := devca.Names
	if flag.NArg() > 0 {
		names = flag.Args()
	}
	if err := devca.Ensure(*dir, *force, names...); err != nil {
		fmt.Fprintln(os.Stderr, "devca:", err)
		os.Exit(1)
	}
	abs, _ := filepath.Abs(*dir)
	fmt.Printf("certificates in %s\nbuf curl as the developer:\n  bin/buf curl --cacert %[1]s/ca.crt --cert %[1]s/developer.crt --key %[1]s/developer.key --protocol grpc https://localhost:9100/...\n", abs)
}
