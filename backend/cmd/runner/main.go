package main

import (
	"context"
	"github.com/PythonSharpov/auto_file_research/backend/internal/runner"
	"log"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runner.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
