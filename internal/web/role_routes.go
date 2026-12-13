package web

import (
	"net/http"
	"strings"

	"uppies/internal/store"
)

func rolePrefixFromPath(path string) string {
	switch {
	case strings.HasPrefix(path, "/editor/"):
		return "/editor"
	case strings.HasPrefix(path, "/viewer/"):
		return "/viewer"
	default:
		return "/admin"
	}
}

func rolePath(r *http.Request, suffix string) string {
	return rolePrefixFromPath(r.URL.Path) + suffix
}

func (s *Server) sessionRolePrefix(r *http.Request) (string, error) {
	userID, _, ok, err := s.sessionUser(r)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", store.ErrNotFound
	}
	user, err := s.store.UserByID(r.Context(), userID)
	if err != nil {
		return "", err
	}
	return rolePrefix(user.Role), nil
}

// roleResourceAliases redirects old admin URLs and mismatched role prefixes to
// the signed-in user's canonical route.
func (s *Server) roleResourceAliases(next http.Handler, resources ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, resource := range resources {
			for _, prefix := range []string{"/admin", "/editor", "/viewer"} {
				base := prefix + "/" + resource
				if r.URL.Path != base && !strings.HasPrefix(r.URL.Path, base+"/") {
					continue
				}
				suffix := strings.TrimPrefix(r.URL.Path, base)
				if resource == "appearance" && suffix != "" && suffix != "/preferences" {
					continue
				}
				canonicalResource := resource
				legacyProjectsPath := resource == "projects"
				if legacyProjectsPath {
					canonicalResource = "status-pages"
				}
				userID, _, ok, err := s.sessionUser(r)
				if err != nil {
					s.fail(w, r, err)
					return
				}
				role := store.RoleAdmin
				if ok {
					user, err := s.store.UserByID(r.Context(), userID)
					if err != nil {
						s.fail(w, r, err)
						return
					}
					role = user.Role
				} else if prefix != "/admin" || !legacyProjectsPath {
					next.ServeHTTP(w, r)
					return
				}
				target := rolePrefix(role) + "/" + canonicalResource + suffix
				if target == r.URL.Path {
					next.ServeHTTP(w, r)
					return
				}
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				status := http.StatusFound
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					status = http.StatusTemporaryRedirect
				}
				if legacyProjectsPath && prefix == "/admin" && role == store.RoleAdmin {
					if r.Method == http.MethodGet || r.Method == http.MethodHead {
						status = http.StatusMovedPermanently
					} else {
						status = http.StatusPermanentRedirect
					}
				}
				http.Redirect(w, r, target, status)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
