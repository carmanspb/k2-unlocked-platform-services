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
	controlPath := flag.String("control-socket", "", "local Print Watch control socket path")
	flag.Parse()
	c, err := readConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Print Watch inference deadlines: bed_debris_ms=%d failed_print_ms=%d",
		c.InferenceTimeoutMS, c.PrintInferenceTimeoutMS)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := newService(c)
	s.configPath = *configPath
	if *controlPath != "" {
		listener, err := listenControl(*controlPath)
		if err != nil {
			log.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := s.serveControl(ctx, listener); err != nil {
				log.Printf("Print Watch control socket: %v", err)
				stop()
			}
		}()
		defer func() {
			stop()
			<-done
		}()
	}
	serveAgent(ctx, c, s)
}
