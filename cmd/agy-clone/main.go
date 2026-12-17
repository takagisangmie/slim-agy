package main

import (
	"agy/internal/app"
	"context"
	"os"
)

func main() {
	ctx := context.Background()
	code := app.Main(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	os.Exit(code)
}
