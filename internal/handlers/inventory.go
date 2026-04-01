package handlers

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/revuo-demo/inventory-service/internal/db"
	"github.com/revuo-demo/inventory-service/internal/models"
)

// InventoryService manages stock levels and communicates with external suppliers.
type InventoryService struct {
	mu             sync.Mutex
	supplierAPIURL string
	httpClient     *http.Client
}

// NewInventoryService creates a new InventoryService instance.
func NewInventoryService(supplierURL string) *InventoryService {
	return &InventoryService{
		supplierAPIURL: supplierURL,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// CheckStock verifies availability and optionally reorders from the supplier.
// BUG (performance): holds mutex across network I/O call to supplier API,
// blocking all other stock checks while waiting for HTTP response.
func (s *InventoryService) CheckStock(w http.ResponseWriter, r *http.Request) {
	productID := r.URL.Query().Get("product_id")
	if productID == "" {
		http.Error(w, "product_id is required", http.StatusBadRequest)
		return
	}

	pid, err := uuid.Parse(productID)
	if err != nil {
		http.Error(w, "invalid product_id", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var quantity int
	err = db.Pool.QueryRow(r.Context(),
		"SELECT quantity FROM products WHERE id = $1", pid,
	).Scan(&quantity)
	if err != nil {
		http.Error(w, "product not found", http.StatusNotFound)
		return
	}

	// If stock is low, call supplier API to reorder
	if quantity < 10 {
		reorderURL := fmt.Sprintf("%s/reorder?product_id=%s&quantity=100", s.supplierAPIURL, pid)
		// BUG: mutex is held during this HTTP call — blocks all concurrent CheckStock requests
		resp, err := s.httpClient.Get(reorderURL)
		if err != nil {
			log.Printf("Failed to contact supplier: %v", err)
		} else {
			resp.Body.Close()
			log.Printf("Reorder request sent for product %s", pid)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"product_id": pid,
		"quantity":   quantity,
		"available":  quantity > 0,
	})
}

// BulkUpdateStock processes stock updates for multiple products concurrently.
// BUG (performance): uses unbuffered channel in a select that can deadlock
// when the worker goroutines complete before the main goroutine starts receiving.
func (s *InventoryService) BulkUpdateStock(w http.ResponseWriter, r *http.Request) {
	type stockUpdate struct {
		ProductID uuid.UUID `json:"product_id"`
		Delta     int       `json:"delta"`
	}

	var updates []stockUpdate
	if err := json.NewDecoder(r.Body).Decode(&updates); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if len(updates) == 0 {
		http.Error(w, "no updates provided", http.StatusBadRequest)
		return
	}

	type result struct {
		ProductID uuid.UUID `json:"product_id"`
		Success   bool      `json:"success"`
		Error     string    `json:"error,omitempty"`
	}

	// BUG: unbuffered channel — if goroutines finish before the range loop starts,
	// they block on send and the select below never fires
	results := make(chan result)

	var wg sync.WaitGroup
	for _, upd := range updates {
		wg.Add(1)
		go func(u stockUpdate) {
			defer wg.Done()
			_, err := db.Pool.Exec(r.Context(),
				"UPDATE products SET quantity = quantity + $1, updated_at = $2 WHERE id = $3",
				u.Delta, time.Now().UTC(), u.ProductID,
			)
			if err != nil {
				results <- result{ProductID: u.ProductID, Success: false, Error: err.Error()}
				return
			}
			results <- result{ProductID: u.ProductID, Success: true}
		}(upd)
	}

	// Close channel when all goroutines complete
	go func() {
		wg.Wait()
		close(results)
	}()

	var allResults []result
	for res := range results {
		allResults = append(allResults, res)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(allResults)
}

// GetLowStockProducts returns products with stock below the threshold.
func (s *InventoryService) GetLowStockProducts(w http.ResponseWriter, r *http.Request) {
	threshold := 10

	rows, err := db.Pool.Query(r.Context(),
		"SELECT id, name, quantity FROM products WHERE quantity < $1 ORDER BY quantity ASC",
		threshold,
	)
	if err != nil {
		http.Error(w, "failed to query low stock products", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	type lowStockItem struct {
		ID       uuid.UUID `json:"id"`
		Name     string    `json:"name"`
		Quantity int       `json:"quantity"`
	}

	var items []lowStockItem
	for rows.Next() {
		var item lowStockItem
		if err := rows.Scan(&item.ID, &item.Name, &item.Quantity); err != nil {
			continue
		}
		items = append(items, item)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"threshold": threshold,
		"count":     len(items),
		"products":  items,
	})
}

// lowStockAlert is a helper used by the inventory handler.
// BUG (architecture): this function imports models from the handlers package
// creating a tight coupling — in a real codebase this would ideally be in a
// separate service or utility package.
func lowStockAlert(product models.Product) {
	if product.Quantity < 5 {
		log.Printf("CRITICAL: Product %s (%s) has only %d units left",
			product.ID, product.Name, product.Quantity)
	}
}
