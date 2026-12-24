// Command simulator is a Claude Code simulator for testing marvel orchestration.
// It simulates context window pressure with configurable tick rate and OTEL export.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	marvelotel "github.com/arcavenae/marvel/internal/otel"
	"github.com/arcavenae/marvel/internal/simulator"
)

// Set by -ldflags at build time, as in marvel itself.
var (
	version = "dev"
	channel = "dev"
)

// versionLine is what -version prints. marvel version reads it to compare this
// build with its own, so the shape is fixed: program, version, (channel).
func versionLine(version, channel string) string {
	return fmt.Sprintf("marvel-simulator %s (%s)", version, channel)
}

func main() {
	showVersion := flag.Bool("version", false, "print the simulator version and channel, and exit")
	name := flag.String("name", "simulator", "agent name")
	socket := flag.String("socket", "", "marvel daemon socket path")
	scriptPath := flag.String("script", "", "Lua script path")
	otelStdout := flag.Bool("otel-stdout", false, "enable OTEL stdout export")
	tickMs := flag.Int("tick", 3000, "tick interval in milliseconds")
	workspace := flag.String("workspace", "default", "workspace name")
	team := flag.String("team", "default", "team name")
	role := flag.String("role", "", "role name")
	echo := flag.Bool("echo", false, "print each short demo line typed into the simulator; off, it reads no input")
	flag.Parse()
	if *showVersion {
		fmt.Println(versionLine(version, channel))
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Signal handling.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		fmt.Printf("[agent %s] shutting down\n", *name)
		cancel()
	}()

	seed := uint64(time.Now().UTC().UnixNano())
	engine := simulator.NewEngine(*name, seed)

	// OTEL setup.
	if *otelStdout {
		provider, err := marvelotel.NewStdoutMeterProvider()
		if err != nil {
			log.Fatalf("otel provider: %v", err)
		}
		defer func() { _ = marvelotel.Shutdown(ctx, provider) }()

		meter := provider.Meter("marvel.simulator")
		gauge, err := marvelotel.NewContextGauge(meter)
		if err != nil {
			log.Fatalf("otel gauge: %v", err)
		}

		attrs := metric.WithAttributes(
			attribute.String("workspace", *workspace),
			attribute.String("team", *team),
			attribute.String("session", *name),
		)
		engine.OnRecord = func(pct float64) {
			gauge.Record(ctx, pct, attrs)
		}
	}

	// Heartbeat to daemon.
	if *socket != "" {
		sessionKey := *workspace + "/" + *name
		// From the environment rather than a flag: an argv is readable
		// from the process table by every agent on the host, and the
		// token is what separates them.
		token := api.HeartbeatTokenFromEnv()
		engine.OnHeartbeat = func(pct float64) error {
			// The simulator does not know a model name, so it sends none
			// and any prior reading stands. Built through the shared
			// constructor so this producer moves with the contract.
			p := api.NewHeartbeatRequestWithToken(sessionKey, token, pct, "")
			params, _ := json.Marshal(p)
			resp, err := daemonrpc.SendRequest(*socket, daemonrpc.Request{
				Method: "heartbeat",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			return nil
		}
	}

	// Lua scripting.
	var luaEnv *simulator.LuaEnv
	if *scriptPath != "" {
		luaEnv = simulator.NewLuaEnv(*socket, *workspace, *team, *role)
		defer luaEnv.Close()

		if err := luaEnv.LoadScript(*scriptPath); err != nil {
			log.Fatalf("load script %s: %v", *scriptPath, err)
		}
		fmt.Printf("[agent %s] loaded script: %s\n", *name, *scriptPath)

		engine.OnTick = func(pct float64, tick int) {
			if err := luaEnv.CallOnTick(pct, tick); err != nil {
				fmt.Printf("[agent %s] lua error: %v\n", *name, err)
			}
		}
	}

	fmt.Printf("[agent %s] starting | workspace=%s team=%s role=%s tick=%dms\n",
		*name, *workspace, *team, *role, *tickMs)

	// A demo types a task into a seat and shows that it arrived. Nothing acts
	// on the line.
	if *echo {
		go func() {
			lines := bufio.NewScanner(os.Stdin)
			for lines.Scan() {
				fmt.Printf("[agent %s] received: %s\n", *name, lines.Text())
			}
		}()
	}

	engine.Run(ctx, time.Duration(*tickMs)*time.Millisecond)
}
