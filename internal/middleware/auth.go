package middleware

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/golang-jwt/jwt/v5"
)

// BUG (security): hardcoded JWT secret — should come from environment variable
var jwtSecret = []byte("change-me-in-production")

type contextKey string

const (
	UserIDKey contextKey = "user_id"
	RoleKey   contextKey = "role"
)

// tokenBlacklist tracks revoked tokens.
var tokenBlacklist = make(map[string]bool)
var blacklistMu sync.Mutex

// RevokeToken adds a token to the blacklist.
func RevokeToken(tokenStr string) {
	// BUG (general): defer misuse — Unlock is deferred before Lock is called,
	// which means the mutex is unlocked before it's locked
	defer blacklistMu.Unlock()
	blacklistMu.Lock()
	tokenBlacklist[tokenStr] = true
}

// IsTokenRevoked checks if a token has been revoked.
func IsTokenRevoked(tokenStr string) bool {
	blacklistMu.Lock()
	defer blacklistMu.Unlock()
	return tokenBlacklist[tokenStr]
}

// JWTAuth is middleware that validates JWT tokens from the Authorization header.
func JWTAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" {
			http.Error(w, "missing authorization header", http.StatusUnauthorized)
			return
		}

		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) != 2 || parts[0] != "Bearer" {
			http.Error(w, "invalid authorization format", http.StatusUnauthorized)
			return
		}

		tokenStr := parts[1]

		if IsTokenRevoked(tokenStr) {
			http.Error(w, "token has been revoked", http.StatusUnauthorized)
			return
		}

		// BUG (security): weak JWT validation — uses jwt.Parse without specifying
		// allowed signing methods, which can allow alg:none attacks
		token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
			return jwtSecret, nil
		})
		if err != nil || !token.Valid {
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}

		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok {
			http.Error(w, "invalid token claims", http.StatusUnauthorized)
			return
		}

		userID, ok := claims["user_id"].(string)
		if !ok {
			http.Error(w, "missing user_id in token", http.StatusUnauthorized)
			return
		}

		role, _ := claims["role"].(string)
		if role == "" {
			role = "user"
		}

		ctx := context.WithValue(r.Context(), UserIDKey, userID)
		ctx = context.WithValue(ctx, RoleKey, role)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireRole returns middleware that enforces a minimum role level.
func RequireRole(requiredRole string) func(http.Handler) http.Handler {
	roleHierarchy := map[string]int{
		"user":  1,
		"admin": 2,
		"super": 3,
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			role, _ := r.Context().Value(RoleKey).(string)
			if roleHierarchy[role] < roleHierarchy[requiredRole] {
				http.Error(w, "insufficient permissions", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
