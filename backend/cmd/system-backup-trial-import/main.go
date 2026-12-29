package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"clawreef/internal/systembackuptrial"
)

func main() {
	if len(os.Args) == 4 && os.Args[1] == "export-deferred" {
		if err := exportDeferred(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, "could not export the deferred backup; check source registration, archive files, ID and output path")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "trial importer accepts configuration through deployment mounts and environment")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := systembackuptrial.New(os.Getenv).RunArtifactImporter(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "trial importer could not serve the registered upload socket")
		os.Exit(1)
	}
}

func exportDeferred(id, output string) error {
	f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = systembackuptrial.New(os.Getenv).ExportDeferred(context.Background(), id, f)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(output)
	}
	return err
}
