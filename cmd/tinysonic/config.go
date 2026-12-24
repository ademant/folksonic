package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/tsirysndr/tinysonic/internal/config"
)

// runConfig handles `tinysonic config get|set|add|remove|check` (#239). It
// edits the config file directly; the server reads it again only at startup.
func runConfig(args []string) error {
	const usage = "usage: tinysonic config get|set|add|remove|check [-c config] KEY [VALUE]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	cfgPath := fs.String("c", "smolsonic.toml", "path to the TOML config file")
	sub, rest := args[0], args[1:]
	if err := fs.Parse(reorderFlags(rest)); err != nil {
		return err
	}
	pos := fs.Args()

	switch sub {
	case "get":
		if len(pos) != 1 {
			return errors.New("usage: tinysonic config get [-c config] KEY")
		}
		vals, err := config.Get(*cfgPath, pos[0])
		if err != nil {
			return err
		}
		for _, v := range vals {
			fmt.Println(v)
		}
		return nil
	case "set":
		if len(pos) != 2 {
			return errors.New("usage: tinysonic config set [-c config] KEY VALUE")
		}
		if err := config.Set(*cfgPath, pos[0], pos[1]); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "set %s; restart the service to apply it\n", pos[0])
		return nil
	case "add", "remove":
		if len(pos) != 2 || pos[0] != "music_dirs" {
			return fmt.Errorf("usage: tinysonic config %s [-c config] music_dirs PATH", sub)
		}
		var err error
		if sub == "add" {
			err = config.AddMusicDir(*cfgPath, pos[1])
		} else {
			err = config.RemoveMusicDir(*cfgPath, pos[1])
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "%s music folder %s; restart the service to apply it\n", sub, pos[1])
		return nil
	case "check":
		if len(pos) != 0 {
			return errors.New("usage: tinysonic config check [-c config]")
		}
		warnings, err := config.Check(*cfgPath)
		if err != nil {
			return err
		}
		for _, w := range warnings {
			fmt.Fprintln(os.Stderr, "warning:", strings.TrimSpace(w))
		}
		fmt.Println("config is valid")
		return nil
	}
	return errors.New(usage)
}
