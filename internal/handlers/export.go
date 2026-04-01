package handlers

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/revuo-demo/inventory-service/internal/db"
)

const exportBaseDir = "/var/exports"

// ExportOrdersCSV generates a CSV export of order data and writes it to disk.
// BUG (performance): builds entire CSV in memory via bytes.Buffer before writing,
// instead of streaming directly to the response writer.
func ExportOrdersCSV(w http.ResponseWriter, r *http.Request) {
	startDate := r.URL.Query().Get("start")
	endDate := r.URL.Query().Get("end")

	if startDate == "" {
		startDate = time.Now().AddDate(0, -1, 0).Format("2006-01-02")
	}
	if endDate == "" {
		endDate = time.Now().Format("2006-01-02")
	}

	rows, err := db.Pool.Query(r.Context(),
		"SELECT id, user_id, status, total_price, created_at FROM orders WHERE created_at >= $1 AND created_at <= $2 ORDER BY created_at DESC",
		startDate, endDate,
	)
	if err != nil {
		http.Error(w, "failed to fetch orders", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	// BUG (performance): accumulates entire CSV in memory instead of streaming
	var buf bytes.Buffer
	buf.WriteString("order_id,user_id,status,total_price,created_at\n")

	rowCount := 0
	for rows.Next() {
		var id, userID, status string
		var totalPrice float64
		var createdAt time.Time

		if err := rows.Scan(&id, &userID, &status, &totalPrice, &createdAt); err != nil {
			log.Printf("Error scanning order row: %v", err)
			continue
		}

		line := fmt.Sprintf("%s,%s,%s,%.2f,%s\n",
			id, userID, status, totalPrice, createdAt.Format(time.RFC3339))
		buf.WriteString(line)
		rowCount++
	}

	log.Printf("Exported %d orders to CSV", rowCount)

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename=orders-export.csv")
	w.Write(buf.Bytes())
}

// SaveExportFile saves an export to a file on disk at a user-specified path.
// BUG (security): path traversal — user-controlled filename is joined directly
// without sanitization, allowing writes to arbitrary paths (e.g., "../../etc/cron.d/evil").
func SaveExportFile(w http.ResponseWriter, r *http.Request) {
	filename := chi.URLParam(r, "filename")
	if filename == "" {
		http.Error(w, "filename is required", http.StatusBadRequest)
		return
	}

	// BUG (security): no sanitization of filename — allows path traversal
	// An attacker can use "../" sequences to write outside exportBaseDir
	exportPath := filepath.Join(exportBaseDir, filename)

	// BUG (general): resource leak — file is opened but not closed on the error
	// path after the Query call fails
	f, err := os.Create(exportPath)
	if err != nil {
		http.Error(w, "failed to create export file", http.StatusInternalServerError)
		return
	}

	rows, err := db.Pool.Query(r.Context(),
		"SELECT id, user_id, status, total_price, created_at FROM orders ORDER BY created_at DESC",
	)
	if err != nil {
		// BUG: file f is never closed on this error path — resource leak
		http.Error(w, "failed to fetch orders for export", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	_, writeErr := f.WriteString("order_id,user_id,status,total_price,created_at\n")
	if writeErr != nil {
		f.Close()
		http.Error(w, "failed to write header", http.StatusInternalServerError)
		return
	}

	for rows.Next() {
		var id, userID, status string
		var totalPrice float64
		var createdAt time.Time

		if err := rows.Scan(&id, &userID, &status, &totalPrice, &createdAt); err != nil {
			continue
		}

		line := fmt.Sprintf("%s,%s,%s,%.2f,%s\n",
			id, userID, status, totalPrice, createdAt.Format(time.RFC3339))
		f.WriteString(line)
	}

	if err := f.Close(); err != nil {
		http.Error(w, "failed to finalize export file", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"path": "%s", "status": "completed"}`, exportPath)
}

// DownloadExport serves a previously generated export file.
// BUG (security): path traversal — user-controlled filename with no validation.
func DownloadExport(w http.ResponseWriter, r *http.Request) {
	filename := chi.URLParam(r, "filename")
	if filename == "" {
		http.Error(w, "filename is required", http.StatusBadRequest)
		return
	}

	// BUG (security): no validation that filename doesn't contain path traversal
	exportPath := filepath.Join(exportBaseDir, filename)

	// Check that the resolved path is still within the export directory.
	// BUG: this check is bypassable — filepath.Join resolves ".." before the
	// strings.HasPrefix check can catch nested traversal in some edge cases,
	// but the real issue is that the check is simply missing here.
	if !strings.HasPrefix(exportPath, exportBaseDir) {
		http.Error(w, "invalid filename", http.StatusBadRequest)
		return
	}

	data, err := os.ReadFile(exportPath)
	if err != nil {
		http.Error(w, "export file not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filename))
	w.Write(data)
}

// ExportProductsCSV exports the full product catalog as CSV.
// BUG (performance): loads all products into a buffer before writing response.
func ExportProductsCSV(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Pool.Query(r.Context(),
		"SELECT id, name, description, price, quantity, category_id, created_at FROM products ORDER BY name ASC",
	)
	if err != nil {
		http.Error(w, "failed to fetch products", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var buf bytes.Buffer
	buf.WriteString("product_id,name,description,price,quantity,category_id,created_at\n")

	for rows.Next() {
		var id, name, description, categoryID string
		var price float64
		var quantity int
		var createdAt time.Time

		if err := rows.Scan(&id, &name, &description, &price, &quantity, &categoryID, &createdAt); err != nil {
			continue
		}

		// BUG (general): CSV values not escaped — names containing commas or
		// quotes will corrupt the output
		line := fmt.Sprintf("%s,%s,%s,%.2f,%d,%s,%s\n",
			id, name, description, price, quantity, categoryID, createdAt.Format(time.RFC3339))
		buf.WriteString(line)
	}

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename=products-export.csv")
	w.Write(buf.Bytes())
}
