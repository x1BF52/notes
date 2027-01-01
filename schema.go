package main

import (
	"fmt"

	"github.com/pocketbase/pocketbase/core"
)

const (
	postsCollectionName      = "posts"
	usersCollectionName      = "users"
	siteConfigCollectionName = "site_config"
	maxContentChars          = 524288 // 512 KiB
)

func ensureSchema(app core.App) error {
	if err := ensureUsersCollection(app); err != nil {
		return err
	}
	if err := ensurePostsCollection(app); err != nil {
		return err
	}
	if err := ensureSiteConfigCollection(app); err != nil {
		return err
	}
	return ensureRuntimeSettings(app)
}

// ensureUsersCollection ensures the built-in auth collection exists, adds the explicit
// is_owner flag for single-owner enforcement, and locks down native CRUD & auth routes
// so strangers cannot register or brute-force native PocketBase auth endpoints.
func ensureUsersCollection(app core.App) error {
	users, err := app.FindCollectionByNameOrId(usersCollectionName)
	if err != nil || users == nil {
		users = core.NewAuthCollection(usersCollectionName)
	}

	changed := users.IsNew()
	if users.Fields.GetByName("is_owner") == nil {
		users.Fields.Add(&core.BoolField{Name: "is_owner"})
		changed = true
	}
	if users.ListRule != nil {
		users.ListRule = nil
		changed = true
	}
	if users.ViewRule != nil {
		users.ViewRule = nil
		changed = true
	}
	if users.CreateRule != nil {
		users.CreateRule = nil
		changed = true
	}
	if users.UpdateRule != nil {
		users.UpdateRule = nil
		changed = true
	}
	if users.DeleteRule != nil {
		users.DeleteRule = nil
		changed = true
	}
	// Lock native /api/collections/users/auth-* endpoints; owner login goes solely through our rate-limited /login.
	if users.AuthRule != nil {
		users.AuthRule = nil
		changed = true
	}
	if users.PasswordAuth.Enabled {
		users.PasswordAuth.Enabled = false
		changed = true
	}
	if users.OAuth2.Enabled {
		users.OAuth2.Enabled = false
		changed = true
	}
	if users.OTP.Enabled {
		users.OTP.Enabled = false
		changed = true
	}

	if !changed {
		return nil
	}
	if err := app.Save(users); err != nil {
		return fmt.Errorf("lockdown users collection: %w", err)
	}
	return nil
}

func ensurePostsCollection(app core.App) error {
	if col, err := app.FindCollectionByNameOrId(postsCollectionName); err == nil && col != nil {
		changed := false
		if col.ListRule != nil {
			col.ListRule = nil
			changed = true
		}
		if col.ViewRule != nil {
			col.ViewRule = nil
			changed = true
		}
		if col.CreateRule != nil {
			col.CreateRule = nil
			changed = true
		}
		if col.UpdateRule != nil {
			col.UpdateRule = nil
			changed = true
		}
		if col.DeleteRule != nil {
			col.DeleteRule = nil
			changed = true
		}
		if changed {
			if err := app.Save(col); err != nil {
				return fmt.Errorf("lockdown posts collection: %w", err)
			}
		}
		return nil
	}

	col := core.NewBaseCollection(postsCollectionName)
	col.ListRule = nil
	col.ViewRule = nil
	col.CreateRule = nil
	col.UpdateRule = nil
	col.DeleteRule = nil

	col.Fields.Add(
		&core.TextField{
			Name:     "slug",
			Required: true,
			Min:      1,
			Max:      160,
			Pattern:  `^[a-z0-9][a-z0-9-]*$`,
		},
		&core.TextField{
			Name:        "title",
			Required:    true,
			Presentable: true,
			Min:         1,
			Max:         300,
		},
		&core.TextField{
			Name: "summary",
			Max:  1000,
		},
		&core.TextField{
			Name: "content",
			Max:  maxContentChars,
		},
		&core.JSONField{
			Name:    "tags",
			MaxSize: 8192,
		},
		&core.SelectField{
			Name:      "visibility",
			Required:  true,
			MaxSelect: 1,
			Values:    []string{"public", "private"},
		},
		&core.BoolField{
			Name: "pinned",
		},
		&core.AutodateField{
			Name:     "created",
			OnCreate: true,
		},
		&core.AutodateField{
			Name:     "updated",
			OnCreate: true,
			OnUpdate: true,
		},
	)

	col.AddIndex("idx_posts_slug", true, "slug", "")
	col.AddIndex("idx_posts_vis_pinned_updated", false, "visibility, pinned, updated", "")

	if err := app.Save(col); err != nil {
		return fmt.Errorf("create posts collection: %w", err)
	}
	return nil
}

func ensureSiteConfigCollection(app core.App) error {
	if col, err := app.FindCollectionByNameOrId(siteConfigCollectionName); err == nil && col != nil {
		changed := false
		if col.ListRule != nil {
			col.ListRule = nil
			changed = true
		}
		if col.ViewRule != nil {
			col.ViewRule = nil
			changed = true
		}
		if col.CreateRule != nil {
			col.CreateRule = nil
			changed = true
		}
		if col.UpdateRule != nil {
			col.UpdateRule = nil
			changed = true
		}
		if col.DeleteRule != nil {
			col.DeleteRule = nil
			changed = true
		}
		if tf, ok := col.Fields.GetByName("value").(*core.TextField); ok && tf.Max < 2000 {
			tf.Max = 2000
			changed = true
		}
		if changed {
			if err := app.Save(col); err != nil {
				return fmt.Errorf("lockdown site_config collection: %w", err)
			}
		}
		return nil
	}

	col := core.NewBaseCollection(siteConfigCollectionName)
	col.ListRule = nil
	col.ViewRule = nil
	col.CreateRule = nil
	col.UpdateRule = nil
	col.DeleteRule = nil

	col.Fields.Add(
		&core.TextField{
			Name:     "key",
			Required: true,
			Min:      1,
			Max:      64,
			Pattern:  `^[a-z0-9_]+$`,
		},
		&core.TextField{
			Name: "value",
			Max:  2000,
		},
	)
	col.AddIndex("idx_site_config_key", true, "key", "")

	if err := app.Save(col); err != nil {
		return fmt.Errorf("create site_config collection: %w", err)
	}
	return nil
}

// ensureRuntimeSettings applies low-RAM VPS defaults once: disable DB request log
// persistence (prevents auxiliary.db bloat & unauthenticated log flooding) and configure
// in-process daily atomic auto-backups.
func ensureRuntimeSettings(app core.App) error {
	settings := app.Settings()
	changed := false
	if settings.Logs.MaxDays != 0 {
		settings.Logs.MaxDays = 0
		changed = true
	}
	if settings.Logs.LogIP {
		settings.Logs.LogIP = false
		changed = true
	}
	if settings.Backups.Cron == "" {
		settings.Backups.Cron = "0 3 * * *"
		settings.Backups.CronMaxKeep = 5
		changed = true
	}
	if !changed {
		return nil
	}
	if err := app.Save(settings); err != nil {
		return fmt.Errorf("apply runtime settings: %w", err)
	}
	return nil
}
