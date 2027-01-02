// BMS-Balancer-LAC: liest RN150-BMS und Neey-Balancer ueber das ESP32-Gateway.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // Zeitzonen auch im leeren Docker-Image

	"bmsbalancer/internal/app"
	"bmsbalancer/internal/gateway"
	"bmsbalancer/internal/sim"
)

var version = "0.18.0"

func main() {
	listen := flag.String("listen", ":8080", "Adresse der Weboberfläche")
	data := flag.String("data", "data", "Ordner für die Einstellungen")
	demo := flag.Int("demo", 0, "ohne Hardware ausprobieren: Anzahl simulierter Akkus (1 bis 16)")
	reset := flag.Bool("reset-password", false, "vergessene Passwörter der Oberfläche löschen und beenden")
	flag.Parse()
	if *reset {
		if err := app.ResetAccess(filepath.Join(*data, "config.json")); err != nil {
			log.Fatal(err)
		}
		log.Print("Passwörter der Oberfläche gelöscht. Das Programm jetzt neu starten.")
		return
	}
	if err := run(*listen, *data, *demo); err != nil {
		log.Fatal(err)
	}
}

// bmsWrite liest den Hauptschalter fuer das Schreiben ins BMS.
func bmsWrite(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "nein", "0", "false", "aus":
		return false, nil
	case "ja", "1", "true", "an":
		return true, nil
	}
	return false, fmt.Errorf("BMS_SCHREIBEN muss \"ja\" oder \"nein\" sein, nicht %q", v)
}

func run(listen, data string, demo int) error {
	rs485Port, blePort, webPort := gateway.PortRS485, gateway.PortBLE, gateway.PortWeb
	if demo > 0 {
		g, err := sim.Start(min(demo, 16), 1)
		if err != nil {
			return err
		}
		defer g.Close()
		g.Noisy.Store(true)
		rs485Port, blePort, webPort = g.RS485Port, g.BLEPort, g.WebPort
		// Die Demo darf echte Einstellungen nicht anfassen.
		if data, err = os.MkdirTemp("", "bms-demo"); err != nil {
			return err
		}
		defer os.RemoveAll(data)
	}
	a, err := app.New(filepath.Join(data, "config.json"), rs485Port, blePort)
	if err != nil {
		return err
	}
	a.Version, a.Demo, a.WebPort = version, demo > 0, webPort
	if a.BMSWrite, err = bmsWrite(os.Getenv("BMS_SCHREIBEN")); err != nil {
		return err
	}
	a.BMSWrite = a.BMSWrite || demo > 0
	if os.Getenv("BMS_SCHREIBTEST") != "" {
		log.Print("BMS_SCHREIBTEST gilt nicht mehr, der Hauptschalter heißt jetzt BMS_SCHREIBEN")
	}
	if _, port, err := net.SplitHostPort(listen); err == nil {
		a.ListenPort, _ = strconv.Atoi(port)
	}
	if demo > 0 {
		cfg := app.Config{Gateway: "127.0.0.1", Driver: "rn"}
		for i := 1; i <= min(demo, 16); i++ {
			cfg.Addresses = append(cfg.Addresses, i)
			cfg.Balancers = append(cfg.Balancers, app.BalancerRef{MAC: sim.MAC(i), Pack: &i})
		}
		if err := a.SetConfig(cfg); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Addr: listen, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	stopped := make(chan struct{})
	go func() {
		a.Run(ctx)
		close(stopped)
	}()
	log.Printf("BMS-Balancer-LAC %s, Oberfläche auf %s", version, listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	select { // noch bei MQTT abmelden
	case <-stopped:
	case <-time.After(3 * time.Second):
	}
	return nil
}
