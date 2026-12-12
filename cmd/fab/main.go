// Command fab indexes the agent sessions a Dagger engine retains, and serves
// the index over HTTP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/vito/fab"
)

const usage = `usage:
  fab index [--once] [--interval 30s]   sync the engine's sessions into the index
  fab serve [--listen 127.0.0.1:7070] [--interval 30s]   sync periodically and serve HTTP
  fab version (or fab --version)   print the version

fab reads DAGGER_SESSION_PORT and DAGGER_SESSION_TOKEN; run it inside a Dagger
session, e.g. ` + "`dagger api with-session fab serve`" + `. The index lives in
$FAB_HOME/fab.db (default ~/.local/share/fab).
`

// version is what `fab version` prints after "fab ".
const version = "dev"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "index":
		err = index(ctx, args)
	case "serve":
		err = serve(ctx, args)
	case "version", "--version":
		fmt.Println("fab", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "fab: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fab:", err)
		os.Exit(1)
	}
}

func index(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("index", flag.ExitOnError)
	once := fs.Bool("once", false, "sync once, print a summary, and exit")
	interval := fs.Duration("interval", 30*time.Second, "time between syncs")
	fs.Parse(args)

	client, st, err := setup()
	if err != nil {
		return err
	}
	defer st.Close()

	if *once {
		res, err := sync(ctx, client, st)
		if err != nil {
			return err
		}
		fmt.Println(res)
		return nil
	}
	return every(ctx, *interval, func() {
		if res, err := sync(ctx, client, st); err != nil {
			log.Printf("sync: %v", err)
		} else {
			log.Print(res)
		}
	})
}

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:7070", "address to serve HTTP on (unauthenticated)")
	interval := fs.Duration("interval", 30*time.Second, "time between syncs")
	fs.Parse(args)

	client, st, err := setup()
	if err != nil {
		return err
	}
	defer st.Close()

	// Keep serving what is indexed even if the engine is unreachable.
	go every(ctx, *interval, func() {
		if res, err := sync(ctx, client, st); err != nil {
			log.Printf("sync: %v", err)
		} else {
			log.Print(res)
		}
	})

	srv := &http.Server{Addr: *listen, Handler: fab.Handler(st)}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Printf("serving on %s", *listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func setup() (*fab.Client, *fab.Store, error) {
	client, err := fab.ClientFromEnv()
	if err != nil {
		return nil, nil, err
	}
	home := os.Getenv("FAB_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return nil, nil, fmt.Errorf("FAB_HOME not set and no home directory: %w", err)
		}
		home = filepath.Join(dir, ".local", "share", "fab")
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, nil, err
	}
	st, err := fab.OpenStore(filepath.Join(home, "fab.db"))
	if err != nil {
		return nil, nil, err
	}
	return client, st, nil
}

// sync records one complete listing. A failed listing changes nothing, so
// an unreachable engine never marks sessions gone.
func sync(ctx context.Context, client *fab.Client, st *fab.Store) (fab.SyncResult, error) {
	archives, err := client.Archives(ctx)
	if err != nil {
		return fab.SyncResult{}, err
	}
	return st.Sync(ctx, archives, client.Self, time.Now())
}

// every runs f now and then every interval until ctx is done.
func every(ctx context.Context, interval time.Duration, f func()) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
