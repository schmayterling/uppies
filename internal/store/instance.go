package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
)

// InstanceSettings are the settings of the whole install, as opposed to one project.
type InstanceSettings struct {
	// Name is shown in the admin sidebar and on the public list of status pages.
	Name string
	// NavLinks holds the links shown on the public list.
	NavLinks string
	// PublicURL is the preferred origin for public links and search metadata.
	PublicURL string
	// Theme and AccentHue style unauthenticated admin/sign-in pages: "auto",
	// "light" or "dark", and a hue from 0 to 360. Signed-in admin pages use
	// both preferences from the account.
	Theme     string
	AccentHue int
	// PublicList decides whether the front page lists the status pages to anyone.
	PublicList bool
	// LoginLayout places the sign-in form: "split" puts it in a column on the
	// left with the background beside it, "centered" puts it in a card over the background.
	LoginLayout string
	// LoginBackground is what the sign-in page shows behind or beside the
	// form: "plain", "gradient" or "image", the uploaded one.
	LoginBackground string
	// ListLayout draws the public list of status pages: "rows" is a page
	// with one row per status page, "cards" a page with a grid of cards, and
	// "compact" a small card in the middle of the screen.
	ListLayout string
	// ListAnnouncement and ListAnnouncementColor set the pinned message above the public list.
	ListAnnouncement      string
	ListAnnouncementColor string
	// ListFooterText and ListShowPoweredBy customize the public homepage footer.
	ListFooterText    string
	ListShowPoweredBy bool
	// GraphFill is how graphs are filled unless a status page or a monitor says otherwise: one of GraphFills.
	GraphFill string
	// OIDCAllowedDomains is a newline-separated exact-domain allowlist for
	// verified OIDC email addresses. An empty value denies OIDC link and login.
	OIDCAllowedDomains string
	// Timezone is the IANA name of the zone the admin pages show times in,
	// and public pages when the visitor's browser does not tell its own.
	// Empty means UTC.
	Timezone string
}

// Sign-in page choices.
var (
	LoginLayouts     = []string{"split", "centered"}
	LoginBackgrounds = []string{"plain", "gradient", "image"}
	ListLayouts      = []string{"rows", "cards", "compact"}
)

// Instance image kinds: the background of the sign-in page, the favicon of
// every page that is not a status page with a favicon of its own, and the
// logo beside the site name on the public list and the sign-in page.
const (
	ImageLoginBackground = "login_background"
	ImageInstanceFavicon = "favicon"
	ImageInstanceLogo    = "logo"
)

// MaxBackgroundBytes is the largest instance image the schema accepts.
const MaxBackgroundBytes = 2 << 20

// defaultInstance is what a fresh install uses until something is saved.
var defaultInstance = InstanceSettings{
	Name: "uppies", Theme: "auto", AccentHue: 200, PublicList: true,
	LoginLayout: "split", LoginBackground: "gradient", ListLayout: "rows", GraphFill: "gradient",
}

// InstanceFacts describes the live database and the records it contains.
type InstanceFacts struct {
	Schema, StatusPages, Monitors, Paused, Channels, Users int
}

func (s *Store) InstanceFacts(ctx context.Context) (InstanceFacts, error) {
	facts := InstanceFacts{Schema: s.schema}
	err := s.db.QueryRowContext(ctx, `
		select (select count(*) from projects), count(*), count(case when paused = 1 then 1 end),
			(select count(*) from alert_channels), (select count(*) from users)
		from monitors`).Scan(&facts.StatusPages, &facts.Monitors, &facts.Paused, &facts.Channels, &facts.Users)
	return facts, err
}

// Instance returns the instance settings, with defaults for what was never saved.
func (s *Store) Instance(ctx context.Context) (InstanceSettings, error) {
	settings := defaultInstance
	rows, err := s.db.QueryContext(ctx, "select instance_settings.key, value from instance_settings")
	if err != nil {
		return settings, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return settings, err
		}
		switch key {
		case "name":
			settings.Name = value
		case "nav_links":
			settings.NavLinks = value
		case "public_url":
			settings.PublicURL = value
		case "theme":
			settings.Theme = value
		case "accent_hue":
			// A value that is not a number keeps the default.
			if hue, err := strconv.Atoi(value); err == nil {
				settings.AccentHue = hue
			}
		case "public_list":
			settings.PublicList = value == "1"
		case "login_layout":
			settings.LoginLayout = value
		case "login_background":
			settings.LoginBackground = value
		case "list_layout":
			settings.ListLayout = value
		case "list_announcement":
			settings.ListAnnouncement = value
		case "list_announcement_color":
			settings.ListAnnouncementColor = value
		case "list_footer_text":
			settings.ListFooterText = value
		case "list_show_powered_by":
			settings.ListShowPoweredBy = value == "1"
		case "graph_fill":
			settings.GraphFill = value
		case "oidc_allowed_domains":
			settings.OIDCAllowedDomains = value
		case "timezone":
			settings.Timezone = value
		}
	}
	return settings, rows.Err()
}

// SaveInstance stores all instance settings.
func (s *Store) SaveInstance(ctx context.Context, settings InstanceSettings) error {
	publicList := "0"
	if settings.PublicList {
		publicList = "1"
	}
	listPoweredBy := "0"
	if settings.ListShowPoweredBy {
		listPoweredBy = "1"
	}
	values := map[string]string{
		"name": settings.Name, "nav_links": settings.NavLinks, "public_url": settings.PublicURL,
		"theme":      settings.Theme,
		"accent_hue": strconv.Itoa(settings.AccentHue), "public_list": publicList,
		"login_layout": settings.LoginLayout, "login_background": settings.LoginBackground,
		"list_layout": settings.ListLayout, "graph_fill": settings.GraphFill,
		"list_announcement": settings.ListAnnouncement, "list_announcement_color": settings.ListAnnouncementColor,
		"list_footer_text": settings.ListFooterText, "list_show_powered_by": listPoweredBy,
		"oidc_allowed_domains": settings.OIDCAllowedDomains,
		"timezone":             settings.Timezone,
	}
	statement := `insert into instance_settings (key, value) values (?, ?)
		on conflict (key) do update set value = excluded.value`
	if s.Backend() == MariaDB {
		statement = "insert into instance_settings (`key`, value) values (?, ?) on duplicate key update value = values(value)"
	}
	return s.write(ctx, func(tx *transaction) error {
		for key, value := range values {
			if _, err := tx.ExecContext(ctx, statement, key, value); err != nil {
				return err
			}
		}
		return nil
	})
}

const (
	RoleAdmin  = "admin"
	RoleEditor = "editor"
	RoleViewer = "viewer"
)

func UserRoles() []string { return []string{RoleAdmin, RoleEditor, RoleViewer} }

func ValidUserRole(role string) bool {
	switch role {
	case RoleAdmin, RoleEditor, RoleViewer:
		return true
	default:
		return false
	}
}

// User is an account that can sign in to Uppies.
type User struct {
	ID          int64
	Username    string
	Email       string
	Role        string
	Theme       string
	AccentHue   int
	CreatedAtMs int64
	// MFAEnrolled is populated only by SessionAccount (the request path);
	// other loaders leave it false. Used for the mandatory-admin gate.
	MFAEnrolled bool
}

// ErrUsernameTaken is returned when a username is already in use.
var ErrUsernameTaken = errors.New("username already in use")

// ErrLastUser is returned when deleting the only account, which would lock everyone out.
var ErrLastUser = errors.New("the last account cannot be deleted")

// ErrLastAdmin is returned when changing or deleting the last administrator.
var ErrLastAdmin = errors.New("the last administrator cannot be removed")

// Users lists accounts, oldest first.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, "select id, username, email, role, theme, accent_hue, created_at_ms from users order by id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.Role, &u.Theme, &u.AccentHue, &u.CreatedAtMs); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// CreateUser adds an administrator account, or returns ErrUsernameTaken.
func (s *Store) CreateUser(ctx context.Context, username, passwordHash string, nowMs int64) error {
	return s.CreateUserWithRole(ctx, username, "", RoleAdmin, passwordHash, nowMs)
}

// CreateUserWithRole adds an account, or returns ErrUsernameTaken.
func (s *Store) CreateUserWithRole(ctx context.Context, username, email, role, passwordHash string, nowMs int64) error {
	if !ValidUserRole(role) {
		return errors.New("invalid user role")
	}
	_, err := s.db.ExecContext(ctx,
		"insert into users (username, email, role, password_hash, created_at_ms) values (?, ?, ?, ?, ?)",
		username, email, role, passwordHash, nowMs)
	if isUnique(err) {
		return ErrUsernameTaken
	}
	return err
}

// UserByID returns one account or ErrNotFound.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx,
		"select id, username, email, role, theme, accent_hue, created_at_ms from users where id = ?", id).
		Scan(&u.ID, &u.Username, &u.Email, &u.Role, &u.Theme, &u.AccentHue, &u.CreatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// UpdateUserAppearance sets the signed-in account's admin-interface theme and accent hue.
func (s *Store) UpdateUserAppearance(ctx context.Context, id int64, theme string, accentHue int) error {
	if theme != "auto" && theme != "light" && theme != "dark" {
		return errors.New("invalid user theme")
	}
	if accentHue < 0 || accentHue > 360 {
		return errors.New("invalid user accent hue")
	}
	return s.write(ctx, func(tx *transaction) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "select exists (select 1 from users where id = ?)", id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		_, err := tx.ExecContext(ctx, "update users set theme = ?, accent_hue = ? where id = ?", theme, accentHue, id)
		return err
	})
}

// UpdateUser replaces an account's username, contact email, and role.
func (s *Store) UpdateUser(ctx context.Context, id int64, username, email, role string) error {
	if !ValidUserRole(role) {
		return errors.New("invalid user role")
	}
	return s.updateUserFields(ctx, id, username, email, role, true)
}

// UpdateUserProfile replaces an account's own username. Contact email stays
// administrator-managed because it is a password-reset destination.
func (s *Store) UpdateUserProfile(ctx context.Context, id int64, username string) error {
	return s.updateUserFields(ctx, id, username, "", "", false)
}

func (s *Store) updateUserFields(ctx context.Context, id int64, username, email, role string, updateEmail bool) error {
	return s.write(ctx, func(tx *transaction) error {
		if updateEmail {
			var currentRole string
			if err := tx.QueryRowContext(ctx, "select role from users where id = ?", id).Scan(&currentRole); errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			} else if err != nil {
				return err
			}
			if currentRole == RoleAdmin && role != RoleAdmin {
				var admins int
				if err := tx.QueryRowContext(ctx, "select count(*) from users where role = ?", RoleAdmin).Scan(&admins); err != nil {
					return err
				}
				if admins <= 1 {
					return ErrLastAdmin
				}
			}
		}
		var result sql.Result
		var err error
		if !updateEmail {
			result, err = tx.ExecContext(ctx, "update users set username = ? where id = ?", username, id)
		} else {
			result, err = tx.ExecContext(ctx,
				"update users set username = ?, email = ?, role = ? where id = ?", username, email, role, id)
		}
		if isUnique(err) {
			return ErrUsernameTaken
		}
		if err != nil {
			return err
		}
		if err := requireOneRow(result); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "delete from password_resets where user_id = ?", id)
		return err
	})
}

// DeleteUser removes an account and its sessions. It returns ErrLastUser
// when it is the only account, and ErrNotFound when it does not exist.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *transaction) error {
		var role string
		if err := tx.QueryRowContext(ctx, "select role from users where id = ?", id).Scan(&role); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, "select count(*) from users").Scan(&count); err != nil {
			return err
		}
		if count <= 1 {
			return ErrLastUser
		}
		if role == RoleAdmin {
			var admins int
			if err := tx.QueryRowContext(ctx, "select count(*) from users where role = ?", RoleAdmin).Scan(&admins); err != nil {
				return err
			}
			if admins <= 1 {
				return ErrLastAdmin
			}
		}
		res, err := tx.ExecContext(ctx, "delete from users where id = ?", id)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// SetPassword replaces an account's password hash and ends its other sessions,
// keeping the one that made the change.
func (s *Store) SetPassword(ctx context.Context, userID int64, passwordHash, keepTokenHash string) error {
	return s.write(ctx, func(tx *transaction) error {
		res, err := tx.ExecContext(ctx, "update users set password_hash = ? where id = ?", passwordHash, userID)
		if err != nil {
			return err
		}
		if err := requireOneRow(res); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "delete from sessions where user_id = ? and token_hash <> ?", userID, keepTokenHash)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "delete from password_resets where user_id = ?", userID)
		return err
	})
}

// RevokeOtherSessions ends every session of a user except keepTokenHash
// (empty revokes all). Used after credential/identity changes so a
// stolen session does not outlive the change (AUTH-08/AUTH-14).
func (s *Store) RevokeOtherSessions(ctx context.Context, userID int64, keepTokenHash string) error {
	return s.write(ctx, func(tx *transaction) error {
		_, err := tx.ExecContext(ctx, "delete from sessions where user_id = ? and token_hash <> ?", userID, keepTokenHash)
		return err
	})
}

// PasswordHashByID returns the password hash of an account, or ErrNotFound.
func (s *Store) PasswordHashByID(ctx context.Context, userID int64) (string, error) {
	var hash string
	err := s.db.QueryRowContext(ctx, "select password_hash from users where id = ?", userID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return hash, err
}

// LogoVersions returns, for each project that has a logo, when it was last changed.
func (s *Store) LogoVersions(ctx context.Context) (map[int64]int64, error) {
	rows, err := s.db.QueryContext(ctx, "select project_id, updated_at_ms from project_images where kind = ?", ImageLogo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := make(map[int64]int64)
	for rows.Next() {
		var projectID, updatedAtMs int64
		if err := rows.Scan(&projectID, &updatedAtMs); err != nil {
			return nil, err
		}
		versions[projectID] = updatedAtMs
	}
	return versions, rows.Err()
}

// SetInstanceImage stores or replaces one of the install's images.
func (s *Store) SetInstanceImage(ctx context.Context, kind, contentType string, data []byte, nowMs int64) error {
	blob, value := s.blobParameter(data)
	conflict := `on conflict (kind) do update set
		content_type = excluded.content_type, data = excluded.data, updated_at_ms = excluded.updated_at_ms`
	if s.Backend() == MariaDB {
		conflict = "on duplicate key update content_type = values(content_type), data = values(data), updated_at_ms = values(updated_at_ms)"
	}
	_, err := s.db.ExecContext(ctx,
		"insert into instance_images (kind, content_type, data, updated_at_ms) values (?, ?, "+blob+", ?) "+conflict,
		kind, contentType, value, nowMs)
	return err
}

// blobParameter uses an explicit hex decoder for TursoPG's text-form binds.
func (s *Store) blobParameter(data []byte) (string, any) {
	if s.Backend() == TursoPG {
		return "unhex(?)", hex.EncodeToString(data)
	}
	return "?", data
}

// DeleteInstanceImage removes an image. Removing one that does not exist is not an error.
func (s *Store) DeleteInstanceImage(ctx context.Context, kind string) error {
	_, err := s.db.ExecContext(ctx, "delete from instance_images where kind = ?", kind)
	return err
}

// InstanceImage returns an image's content type and bytes, or ErrNotFound.
func (s *Store) InstanceImage(ctx context.Context, kind string) (string, []byte, error) {
	var contentType string
	var data []byte
	err := s.db.QueryRowContext(ctx, "select content_type, data from instance_images where kind = ?", kind).
		Scan(&contentType, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	return contentType, data, err
}

// InstanceImageVersion returns when an image was last changed, or 0 when there is none.
func (s *Store) InstanceImageVersion(ctx context.Context, kind string) (int64, error) {
	var updatedAtMs int64
	err := s.db.QueryRowContext(ctx, "select updated_at_ms from instance_images where kind = ?", kind).Scan(&updatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return updatedAtMs, err
}
