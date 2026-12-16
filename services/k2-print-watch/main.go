package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	configPath := flag.String("config", "/mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/print-watch.cfg", "service configuration")
	flag.Parse()
	c, err := readConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := newService(c)
	s.configPath = *configPath
	serveAgent(ctx, c, s)
}
