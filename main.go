package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
	"github.com/spf13/cobra"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static/*
var staticFS embed.FS

var backupNameRegex = regexp.MustCompile(`^@?[A-Za-z0-9._-]+\.zip$`)
var manualBackupNameRegex = regexp.MustCompile(`^[A-Za-z0-9._-]+\.zip$`)

func main() {
	// Tighten SQLite connection pools for low-RAM single-core VPS deployment.
	app := pocketbase.NewWithConfig(pocketbase.Config{
		DataMaxOpenConns: 6,
		DataMaxIdleConns: 2,
		AuxMaxOpenConns:  2,
		AuxMaxIdleConns:  1,
	})

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		// Disable default 30-minute superuser installer link in startup logs.
		se.InstallerFunc = nil

		cfg, err := loadConfig()
		if err != nil {
			return fmt.Errorf("config error: %w", err)
		}
		srv, err := newServer(cfg, templatesFS, staticFS)
		if err != nil {
			return fmt.Errorf("server init error: %w", err)
		}
		if err := ensureSchema(se.App); err != nil {
			return err
		}
		if err := srv.loadSiteMeta(se.App); err != nil {
			return fmt.Errorf("load site meta: %w", err)
		}
		srv.registerRoutes(se)
		title, _ := srv.siteMeta()
		log.Printf("notes ready: site=%q agent_tokens=%d secure_cookie=%s",
			title, len(cfg.AgentHashes), cfg.SecureCookie)
		return se.Next()
	})

	var passwordStdin bool
	createOwnerCmd := &cobra.Command{
		Use:           "create-owner <email> [password]",
		Short:         "Create or update the single owner account in the users collection",
		Args:          cobra.RangeArgs(1, 2),
		SilenceErrors: true,
		SilenceUsage:  true,
		Run: func(cmd *cobra.Command, args []string) {
			if err := runCreateOwner(app, args, passwordStdin); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
		},
	}
	createOwnerCmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Read owner password from stdin (avoids argv/history exposure)")
	app.RootCmd.AddCommand(createOwnerCmd)

	backupCmd := &cobra.Command{
		Use:           "backup [filename.zip]",
		Short:         "Create an offline/maintenance PocketBase ZIP backup inside pb_data/backups",
		Args:          cobra.MaximumNArgs(1),
		SilenceErrors: true,
		SilenceUsage:  true,
		Run: func(cmd *cobra.Command, args []string) {
			if err := runBackup(app, args); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
		},
	}
	app.RootCmd.AddCommand(backupCmd)

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}

// runCreateOwner enforces a strict single-owner model: if an owner already exists, it
// updates that same record (even if email changed) and revokes any accidental extra accounts.
func runCreateOwner(app *pocketbase.PocketBase, args []string, passwordStdin bool) error {
	email := strings.TrimSpace(args[0])
	if email == "" {
		return errors.New("email is required")
	}
	var password string
	switch {
	case passwordStdin:
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return err
		}
		password = strings.TrimRight(string(raw), "\r\n")
	case len(args) == 2:
		password = args[1]
	default:
		password = strings.TrimRight(os.Getenv("NOTES_OWNER_PASSWORD"), "\r\n")
	}
	if len(password) < 8 || len([]byte(password)) > 72 {
		return errors.New("password must be 8 to 72 bytes (pass via --password-stdin, NOTES_OWNER_PASSWORD, or 2nd arg)")
	}

	if !app.IsBootstrapped() {
		if err := app.Bootstrap(); err != nil {
			return err
		}
	}
	if err := ensureSchema(app); err != nil {
		return err
	}

	var existing []*core.Record
	const pageSize = 100
	for offset := 0; ; offset += pageSize {
		batch, err := app.FindRecordsByFilter(usersCollectionName, "id != ''", "+created", pageSize, offset)
		if err != nil {
			return err
		}
		existing = append(existing, batch...)
		if len(batch) < pageSize {
			break
		}
	}

	var owner *core.Record
	if len(existing) > 0 {
		// Prefer an existing is_owner record, otherwise the earliest created user.
		owner = existing[0]
		for _, r := range existing {
			if r.GetBool("is_owner") {
				owner = r
				break
			}
		}
		// Demote any stray non-owner accounts so only one owner exists.
		for _, r := range existing {
			if r.Id != owner.Id && r.GetBool("is_owner") {
				r.Set("is_owner", false)
				r.RefreshTokenKey()
				if err := app.Save(r); err != nil {
					return err
				}
			}
		}
	} else {
		col, err := app.FindCollectionByNameOrId(usersCollectionName)
		if err != nil {
			return err
		}
		owner = core.NewRecord(col)
	}

	owner.Set("email", email)
	owner.Set("verified", true)
	owner.Set("is_owner", true)
	owner.Set("password", password)
	owner.RefreshTokenKey()
	if err := app.Save(owner); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "owner account ready: %s (id=%s)\n", email, owner.Id)
	return nil
}

func runBackup(app *pocketbase.PocketBase, args []string) error {
	name := fmt.Sprintf("notes_backup_%s.zip", time.Now().Format("20060102_150405"))
	if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
		name = strings.TrimSpace(args[0])
	}
	if !manualBackupNameRegex.MatchString(name) || strings.Contains(name, "..") {
		return errors.New("invalid backup filename (allowed: [A-Za-z0-9._-]+.zip)")
	}
	if !app.IsBootstrapped() {
		if err := app.Bootstrap(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := app.CreateBackup(ctx, name); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "%s\n", name)
	return nil
}
