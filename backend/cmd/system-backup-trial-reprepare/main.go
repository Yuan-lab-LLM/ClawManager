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
	svc := systembackuptrial.New(os.Getenv)
	run := svc.RotateAdmittedTarget
	mode := os.Getenv("ROTATION_MODE")
	if mode == "resume-check" || mode == "resume-apply" {
		run = svc.ResumeArchivedTarget
	}
	if len(os.Args) != 1 || (mode != "check" && mode != "apply" && mode != "resume-check" && mode != "resume-apply") {
		fmt.Fprintln(os.Stderr, "trial rotation accepts configuration through deployment-mounted files and environment")
		os.Exit(2)
	}
	log.SetOutput(io.Discard)
	_ = mysql.SetLogger(&mysql.NopLogger{})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	if err := run(ctx, mode == "check" || mode == "resume-check"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("trial rotation step complete")
}
