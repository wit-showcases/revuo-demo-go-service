package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/revuo-demo/inventory-service/internal/db"
	"github.com/revuo-demo/inventory-service/internal/models"
)

// orderCache is a shared in-memory cache for recent orders.
// BUG: race condition — map accessed concurrently without synchronization
var orderCache = make(map[string]*models.Order)

// ListOrders returns orders for the current user.
func ListOrders(w http.ResponseWriter, r *http.Request) {
	userID := r.Context().Value("user_id")
	if userID == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	rows, err := db.Pool.Query(r.Context(),
		"SELECT id, user_id, status, total_price, created_at, updated_at FROM orders WHERE user_id = $1 ORDER BY created_at DESC",
		userID,
	)
	if err != nil {
		http.Error(w, "failed to fetch orders", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var orders []models.Order
	for rows.Next() {
		var o models.Order
		if err := rows.Scan(&o.ID, &o.UserID, &o.Status, &o.TotalPrice, &o.CreatedAt, &o.UpdatedAt); err != nil {
			continue
		}
		orders = append(orders, o)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(orders)
}

// GetOrder retrieves a single order by ID.
// BUG (security): IDOR — does not verify the requesting user owns this order
func GetOrder(w http.ResponseWriter, r *http.Request) {
	idParam := chi.URLParam(r, "id")
	orderID, err := uuid.Parse(idParam)
	if err != nil {
		http.Error(w, "invalid order ID", http.StatusBadRequest)
		return
	}

	// Check cache first — concurrent map read without lock
	if cached, ok := orderCache[orderID.String()]; ok {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(cached)
		return
	}

	var o models.Order
	err = db.Pool.QueryRow(r.Context(),
		"SELECT id, user_id, status, total_price, created_at, updated_at FROM orders WHERE id = $1",
		orderID,
	).Scan(&o.ID, &o.UserID, &o.Status, &o.TotalPrice, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		http.Error(w, "order not found", http.StatusNotFound)
		return
	}

	// Fetch order items
	itemRows, err := db.Pool.Query(r.Context(),
		"SELECT id, order_id, product_id, quantity, unit_price FROM order_items WHERE order_id = $1",
		orderID,
	)
	if err != nil {
		http.Error(w, "failed to fetch order items", http.StatusInternalServerError)
		return
	}
	defer itemRows.Close()

	for itemRows.Next() {
		var item models.OrderItem
		if err := itemRows.Scan(&item.ID, &item.OrderID, &item.ProductID, &item.Quantity, &item.UnitPrice); err != nil {
			continue
		}
		o.Items = append(o.Items, item)
	}

	// Update cache — concurrent map write without lock
	orderCache[orderID.String()] = &o

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(o)
}

// CreateOrder handles the full order creation workflow.
// BUG (architecture): god function — validation, inventory, payment, email, audit
// all in a single 100+ line function with no separation of concerns.
func CreateOrder(w http.ResponseWriter, r *http.Request) {
	userID := r.Context().Value("user_id")
	if userID == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var req models.CreateOrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if len(req.Items) == 0 {
		http.Error(w, "order must have at least one item", http.StatusBadRequest)
		return
	}

	// Validate each item exists and has sufficient stock
	var totalPrice float64
	type validatedItem struct {
		ProductID uuid.UUID
		Quantity  int
		UnitPrice float64
	}
	var items []validatedItem

	for _, item := range req.Items {
		if item.Quantity <= 0 {
			http.Error(w, fmt.Sprintf("invalid quantity for product %s", item.ProductID), http.StatusBadRequest)
			return
		}

		var price float64
		var stock int
		// BUG (performance): no context timeout — DB query could hang indefinitely
		err := db.Pool.QueryRow(context.Background(),
			"SELECT price, quantity FROM products WHERE id = $1", item.ProductID,
		).Scan(&price, &stock)
		if err != nil {
			http.Error(w, fmt.Sprintf("product %s not found", item.ProductID), http.StatusBadRequest)
			return
		}

		if stock < item.Quantity {
			http.Error(w, fmt.Sprintf("insufficient stock for product %s", item.ProductID), http.StatusConflict)
			return
		}

		items = append(items, validatedItem{
			ProductID: item.ProductID,
			Quantity:  item.Quantity,
			UnitPrice: price,
		})
		totalPrice += price * float64(item.Quantity)
	}

	// Create the order
	orderID := uuid.New()
	now := time.Now().UTC()

	tx, err := db.Pool.Begin(r.Context())
	if err != nil {
		http.Error(w, "failed to start transaction", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback(r.Context())

	_, err = tx.Exec(r.Context(),
		`INSERT INTO orders (id, user_id, status, total_price, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		orderID, userID, "pending", totalPrice, now, now,
	)
	if err != nil {
		http.Error(w, "failed to create order", http.StatusInternalServerError)
		return
	}

	for _, item := range items {
		itemID := uuid.New()
		_, err = tx.Exec(r.Context(),
			`INSERT INTO order_items (id, order_id, product_id, quantity, unit_price)
			 VALUES ($1, $2, $3, $4, $5)`,
			itemID, orderID, item.ProductID, item.Quantity, item.UnitPrice,
		)
		if err != nil {
			http.Error(w, "failed to create order item", http.StatusInternalServerError)
			return
		}

		// Decrement inventory
		_, err = tx.Exec(r.Context(),
			"UPDATE products SET quantity = quantity - $1, updated_at = $2 WHERE id = $3",
			item.Quantity, now, item.ProductID,
		)
		if err != nil {
			http.Error(w, "failed to update inventory", http.StatusInternalServerError)
			return
		}
	}

	if err := tx.Commit(r.Context()); err != nil {
		http.Error(w, "failed to commit order", http.StatusInternalServerError)
		return
	}

	// BUG (performance): goroutine leak — spawns goroutine that writes to channel
	// but the channel is never read, so the goroutine blocks forever
	notifyCh := make(chan bool)
	go func() {
		// Simulate sending order confirmation email
		time.Sleep(2 * time.Second)
		log.Printf("Order confirmation sent for order %s", orderID)
		notifyCh <- true
	}()

	// BUG: goroutine leak — channel notifyCh is never read from;
	// the goroutine above blocks on send indefinitely

	// Simulate audit logging
	var auditMu sync.Mutex
	auditMu.Lock()
	log.Printf("Audit: order %s created by user %s, total: %.2f", orderID, userID, totalPrice)
	auditMu.Unlock()

	order := models.Order{
		ID:         orderID,
		UserID:     userID.(uuid.UUID),
		Status:     "pending",
		TotalPrice: totalPrice,
		CreatedAt:  now,
		UpdatedAt:  now,
	}

	// Update cache — concurrent map write without lock
	orderCache[orderID.String()] = &order

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(order)
}
