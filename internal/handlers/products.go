package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/revuo-demo/inventory-service/internal/db"
	"github.com/revuo-demo/inventory-service/internal/models"
)

// ListProducts returns all products with their categories.
func ListProducts(w http.ResponseWriter, r *http.Request) {
	nameFilter := r.URL.Query().Get("name")

	var query string
	if nameFilter != "" {
		// BUG: SQL injection — string interpolation instead of parameterized query
		query = fmt.Sprintf("SELECT id, name, description, price, quantity, category_id, created_at, updated_at FROM products WHERE name LIKE '%%%s%%' ORDER BY created_at DESC", nameFilter)
	} else {
		query = "SELECT id, name, description, price, quantity, category_id, created_at, updated_at FROM products ORDER BY created_at DESC"
	}

	// BUG: rows never closed — missing defer rows.Close()
	rows, _ := db.Pool.Query(r.Context(), query)

	var products []models.ProductWithCategory
	for rows.Next() {
		var p models.Product
		err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.Price, &p.Quantity, &p.CategoryID, &p.CreatedAt, &p.UpdatedAt)
		if err != nil {
			// BUG: error swallowed — continues silently on scan failure
			_ = err
			continue
		}

		// BUG: N+1 query — fetches category individually for each product
		var cat models.Category
		catRow := db.Pool.QueryRow(r.Context(),
			"SELECT id, name, slug FROM categories WHERE id = $1", p.CategoryID)
		catRow.Scan(&cat.ID, &cat.Name, &cat.Slug)

		products = append(products, models.ProductWithCategory{
			Product:  p,
			Category: cat,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(products)
}

// GetProduct retrieves a single product by ID.
func GetProduct(w http.ResponseWriter, r *http.Request) {
	idParam := chi.URLParam(r, "id")
	productID, err := uuid.Parse(idParam)
	if err != nil {
		http.Error(w, "invalid product ID", http.StatusBadRequest)
		return
	}

	var p models.Product
	err = db.Pool.QueryRow(r.Context(),
		"SELECT id, name, description, price, quantity, category_id, created_at, updated_at FROM products WHERE id = $1",
		productID,
	).Scan(&p.ID, &p.Name, &p.Description, &p.Price, &p.Quantity, &p.CategoryID, &p.CreatedAt, &p.UpdatedAt)

	if err == pgx.ErrNoRows {
		http.Error(w, "product not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(p)
}

// CreateProduct handles product creation.
// BUG (architecture): this single function does parsing, validation, DB insert,
// and response formatting — no separation of concerns.
func CreateProduct(w http.ResponseWriter, r *http.Request) {
	var req models.CreateProductRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	if req.Price < 0 {
		http.Error(w, "price must be non-negative", http.StatusBadRequest)
		return
	}

	// Check for duplicate name
	var exists bool
	db.Pool.QueryRow(r.Context(),
		"SELECT EXISTS(SELECT 1 FROM products WHERE name = $1)", req.Name,
	).Scan(&exists)
	if exists {
		http.Error(w, "product with this name already exists", http.StatusConflict)
		return
	}

	product := models.Product{
		ID:          uuid.New(),
		Name:        req.Name,
		Description: req.Description,
		Price:       req.Price,
		Quantity:    req.Quantity,
		CategoryID:  req.CategoryID,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}

	_, err := db.Pool.Exec(r.Context(),
		`INSERT INTO products (id, name, description, price, quantity, category_id, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		product.ID, product.Name, product.Description, product.Price,
		product.Quantity, product.CategoryID, product.CreatedAt, product.UpdatedAt,
	)
	if err != nil {
		http.Error(w, "failed to create product", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(product)
}

// DeleteProduct removes a product from the inventory.
func DeleteProduct(w http.ResponseWriter, r *http.Request) {
	idParam := chi.URLParam(r, "id")
	productID, err := uuid.Parse(idParam)
	if err != nil {
		http.Error(w, "invalid product ID", http.StatusBadRequest)
		return
	}

	tag, err := db.Pool.Exec(r.Context(),
		"DELETE FROM products WHERE id = $1", productID)
	if err != nil {
		http.Error(w, "failed to delete product", http.StatusInternalServerError)
		return
	}

	if tag.RowsAffected() == 0 {
		http.Error(w, "product not found", http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
