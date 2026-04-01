package handlers

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/revuo-demo/inventory-service/internal/db"
)

// HealthResponse is returned by the health check endpoint.
type HealthResponse struct {
	Status    string `json:"status"`
	Timestamp string `json:"timestamp"`
	Database  string `json:"database"`
}

// HealthCheck returns the current health status of the service.
func HealthCheck(w http.ResponseWriter, r *http.Request) {
	dbStatus := "connected"
	if err := db.Pool.Ping(r.Context()); err != nil {
		dbStatus = "disconnected"
	}

	resp := HealthResponse{
		Status:    "ok",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Database:  dbStatus,
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(resp)
}
