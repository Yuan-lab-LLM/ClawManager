// Standalone one-shot worker. Do not link an HTTP handler to this entry point.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"clawreef/internal/systembackuptrial"
	"github.com/go-sql-driver/mysql"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "--execute" {
		fmt.Fprintln(os.Stderr, "requires a registered archive cleanup Job and --execute")
		os.Exit(2)
	}
	log.SetOutput(io.Discard)
	_ = mysql.SetLogger(&mysql.NopLogger{})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 9*time.Minute)
	defer cancel()
	if err := systembackuptrial.New(os.Getenv).RunArchiveCleanup(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("archive cleanup complete")
}
