package localserver

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"unicode"
)

// The sign-in proxy in front of Cineko names the signed-in person in these
// headers. It overwrites whatever a browser sent under the same names, and
// the operator keeps every other way to the listener closed, so they can be
// trusted as they arrive.
const (
	forwardedUserHeader     = "X-Forwarded-User"
	forwardedEmailHeader    = "X-Forwarded-Email"
	forwardedUsernameHeader = "X-Forwarded-Preferred-Username"
	// forwardedGroupsHeader carries the permissions the sign-in app granted
	// the person, comma-separated: the proxy reads them from the ID token's
	// app_permissions claim.
	forwardedGroupsHeader = "X-Forwarded-Groups"
	maximumUserIDLength   = 256
	maximumNameLength     = 128
)

// operatePermission is the sign-in app permission that makes a person an
// operator.
const operatePermission = "operate"

// accountIDPattern matches the id the proxy forwards: a rawsector account
// id, which is a UUID in its canonical lower-case form.
var accountIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Identity is the person a request is made for.
type Identity struct {
	// ID is stable for the person: the OIDC subject the proxy forwards, or
	// the development user.
	ID string
	// Name is what the UI shows: the preferred user name, else the email,
	// else the ID.
	Name string
	// Operator tells whether the person may see the logs and change the
	// scanner settings, which concern everyone: the sign-in app granted them
	// operatePermission, or they are the development user.
	Operator bool
	// Development tells whether the development user stands in for the
	// sign-in proxy. There is no proxy to sign out of then.
	Development bool
}

type identityKey struct{}

// WithIdentity returns ctx carrying identity.
func WithIdentity(ctx context.Context, identity Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, identity)
}

// IdentityFrom returns the person ctx was made for.
func IdentityFrom(ctx context.Context) (Identity, bool) {
	identity, ok := ctx.Value(identityKey{}).(Identity)
	return identity, ok && identity.ID != ""
}

// identityResolver tells who a request is made for.
type identityResolver struct {
	devUser  string
	reserved map[string]struct{}
}

func newIdentityResolver(devUser string, reserved []string) identityResolver {
	resolver := identityResolver{devUser: strings.TrimSpace(devUser), reserved: make(map[string]struct{})}
	for _, id := range reserved {
		resolver.reserved[id] = struct{}{}
	}
	return resolver
}

// resolve reads the person from the proxy headers. Without them it falls
// back to the development user, who is an operator, when one is set.
func (resolver identityResolver) resolve(request *http.Request) (Identity, int) {
	ids := request.Header.Values(forwardedUserHeader)
	if len(ids) == 0 || (len(ids) == 1 && ids[0] == "") {
		if resolver.devUser == "" {
			return Identity{}, http.StatusUnauthorized
		}
		return resolver.developmentIdentity()
	}
	// Anything but one account id did not come from the proxy as it is set
	// up, so nobody is signed in.
	if len(ids) != 1 || !accountIDPattern.MatchString(ids[0]) {
		return Identity{}, http.StatusUnauthorized
	}
	id := ids[0]
	if _, reserved := resolver.reserved[id]; reserved {
		return Identity{}, http.StatusForbidden
	}
	name := displayName(request.Header.Get(forwardedUsernameHeader))
	if name == "" {
		name = displayName(request.Header.Get(forwardedEmailHeader))
	}
	if name == "" {
		name = id
	}
	return Identity{ID: id, Name: name, Operator: granted(request.Header, operatePermission)}, 0
}

func (resolver identityResolver) developmentIdentity() (Identity, int) {
	id := resolver.devUser
	if len(id) > maximumUserIDLength || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		return Identity{}, http.StatusUnauthorized
	}
	if _, reserved := resolver.reserved[id]; reserved {
		return Identity{}, http.StatusForbidden
	}
	return Identity{ID: id, Name: displayName(id), Operator: true, Development: true}, 0
}

// granted reports whether the proxy forwarded permission among the
// person's permissions.
func granted(header http.Header, permission string) bool {
	for _, value := range header.Values(forwardedGroupsHeader) {
		for _, name := range strings.Split(value, ",") {
			if strings.TrimSpace(name) == permission {
				return true
			}
		}
	}
	return false
}

func displayName(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(value))
	if runes := []rune(value); len(runes) > maximumNameLength {
		value = string(runes[:maximumNameLength])
	}
	return value
}

// publicPath reports whether path is served without knowing the person:
// the container health check and the icon every browser asks for.
func publicPath(path string) bool {
	return path == "/healthz" || path == "/favicon.ico"
}

// operatorPath reports whether the request reaches what only operators may
// use. The logs are everyone's: they name every person's showtimes and
// seats. The scanner and the surveyed theaters serve everyone too.
func operatorPath(request *http.Request) bool {
	path := request.URL.Path
	switch {
	case path == "/api/server/settings/scanner":
		return true
	case path == "/api/logs" || strings.HasPrefix(path, "/api/logs/"):
		return path != "/api/logs/client"
	case path == "/api/openings/survey":
		return request.Method != http.MethodGet && request.Method != http.MethodHead
	default:
		return false
	}
}

// requireIdentity answers requests nobody signed in for, and those an
// ordinary person makes for an operator page, and passes the rest on with
// the person in their context.
func (resolver identityResolver) requireIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if publicPath(request.URL.Path) {
			next.ServeHTTP(writer, request)
			return
		}
		identity, status := resolver.resolve(request)
		switch status {
		case http.StatusUnauthorized:
			writer.Header().Set("Cache-Control", "no-store")
			writeJSON(writer, status, map[string]map[string]string{"error": {"message": "로그인이 필요합니다."}})
			return
		case http.StatusForbidden:
			writer.Header().Set("Cache-Control", "no-store")
			writeJSON(writer, status, map[string]map[string]string{"error": {"message": "이 계정으로는 사용할 수 없습니다."}})
			return
		}
		if operatorPath(request) && !identity.Operator {
			writer.Header().Set("Cache-Control", "no-store")
			writeJSON(writer, http.StatusForbidden, map[string]map[string]string{"error": {"message": "운영자만 사용할 수 있습니다."}})
			return
		}
		next.ServeHTTP(writer, request.WithContext(WithIdentity(request.Context(), identity)))
	})
}
