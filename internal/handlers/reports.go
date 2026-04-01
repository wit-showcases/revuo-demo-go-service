package handlers

import (
	"encoding/json"
	"log"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/revuo-demo/inventory-service/internal/db"
)

// RevenueReport holds aggregated revenue data for a time period.
type RevenueReport struct {
	TotalRevenue   float64          `json:"total_revenue"`
	OrderCount     int              `json:"order_count"`
	AverageOrder   float64          `json:"average_order"`
	TopProducts    []ProductRevenue `json:"top_products"`
	DailyBreakdown []DailyRevenue   `json:"daily_breakdown"`
}

// ProductRevenue tracks revenue contribution per product.
type ProductRevenue struct {
	ProductID   string  `json:"product_id"`
	ProductName string  `json:"product_name"`
	Revenue     float64 `json:"revenue"`
	UnitsSold   int     `json:"units_sold"`
}

// DailyRevenue holds revenue aggregated by day.
type DailyRevenue struct {
	Date    string  `json:"date"`
	Revenue float64 `json:"revenue"`
	Orders  int     `json:"orders"`
}

// InventoryReport summarizes current inventory status.
type InventoryReport struct {
	TotalProducts int     `json:"total_products"`
	TotalValue    float64 `json:"total_value"`
	LowStockCount int     `json:"low_stock_count"`
	OutOfStock    int     `json:"out_of_stock"`
}

// GetRevenueReport computes revenue analytics for the requested period.
// BUG (security): no authentication check — anyone can access business metrics.
// BUG (performance): loads entire orders table into memory and aggregates in Go
// instead of using SQL aggregation. Blocks the request goroutine with heavy computation.
func GetRevenueReport(w http.ResponseWriter, r *http.Request) {
	startDate := r.URL.Query().Get("start")
	endDate := r.URL.Query().Get("end")

	if startDate == "" {
		startDate = time.Now().AddDate(0, -1, 0).Format("2006-01-02")
	}
	if endDate == "" {
		endDate = time.Now().Format("2006-01-02")
	}

	// BUG (performance): loads ALL orders and items into memory instead of
	// using SQL GROUP BY / SUM aggregation
	type orderRow struct {
		ID         string
		TotalPrice float64
		CreatedAt  time.Time
		Status     string
	}

	rows, err := db.Pool.Query(r.Context(),
		"SELECT id, total_price, created_at, status FROM orders WHERE created_at >= $1 AND created_at <= $2",
		startDate, endDate,
	)
	if err != nil {
		http.Error(w, "failed to fetch orders", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var orders []orderRow
	for rows.Next() {
		var o orderRow
		if err := rows.Scan(&o.ID, &o.TotalPrice, &o.CreatedAt, &o.Status); err != nil {
			log.Printf("Error scanning order: %v", err)
			continue
		}
		orders = append(orders, o)
	}

	// BUG (performance): synchronous heavy computation in the request handler —
	// calculates all statistics blocking the goroutine
	var totalRevenue float64
	dailyMap := make(map[string]*DailyRevenue)

	for _, o := range orders {
		if o.Status == "cancelled" {
			continue
		}
		totalRevenue += o.TotalPrice

		day := o.CreatedAt.Format("2006-01-02")
		if _, exists := dailyMap[day]; !exists {
			dailyMap[day] = &DailyRevenue{Date: day}
		}
		dailyMap[day].Revenue += o.TotalPrice
		dailyMap[day].Orders++
	}

	// Sort daily breakdown chronologically
	var dailyBreakdown []DailyRevenue
	for _, dr := range dailyMap {
		dailyBreakdown = append(dailyBreakdown, *dr)
	}
	sort.Slice(dailyBreakdown, func(i, j int) bool {
		return dailyBreakdown[i].Date < dailyBreakdown[j].Date
	})

	// Now fetch ALL order items to compute per-product revenue
	// BUG (performance): second full table scan — should be a single joined query
	itemRows, err := db.Pool.Query(r.Context(),
		"SELECT oi.product_id, p.name, oi.quantity, oi.unit_price FROM order_items oi JOIN products p ON oi.product_id = p.id JOIN orders o ON oi.order_id = o.id WHERE o.created_at >= $1 AND o.created_at <= $2 AND o.status != 'cancelled'",
		startDate, endDate,
	)
	if err != nil {
		http.Error(w, "failed to fetch order items", http.StatusInternalServerError)
		return
	}
	defer itemRows.Close()

	productMap := make(map[string]*ProductRevenue)
	for itemRows.Next() {
		var productID, name string
		var qty int
		var unitPrice float64
		if err := itemRows.Scan(&productID, &name, &qty, &unitPrice); err != nil {
			continue
		}

		if _, exists := productMap[productID]; !exists {
			productMap[productID] = &ProductRevenue{
				ProductID:   productID,
				ProductName: name,
			}
		}
		productMap[productID].Revenue += unitPrice * float64(qty)
		productMap[productID].UnitsSold += qty
	}

	var topProducts []ProductRevenue
	for _, pr := range productMap {
		topProducts = append(topProducts, *pr)
	}
	sort.Slice(topProducts, func(i, j int) bool {
		return topProducts[i].Revenue > topProducts[j].Revenue
	})

	// BUG (general): magic numbers — unexplained constants
	if len(topProducts) > 1000 {
		topProducts = topProducts[:50]
	} else if len(topProducts) > 100 {
		topProducts = topProducts[:20]
	} else if len(topProducts) > 10 {
		topProducts = topProducts[:10]
	}

	orderCount := len(orders)
	var avgOrder float64
	if orderCount > 0 {
		avgOrder = math.Round(totalRevenue/float64(orderCount)*100) / 100
	}

	report := RevenueReport{
		TotalRevenue:   math.Round(totalRevenue*100) / 100,
		OrderCount:     orderCount,
		AverageOrder:   avgOrder,
		TopProducts:    topProducts,
		DailyBreakdown: dailyBreakdown,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(report)
}

// GetInventoryReport returns current inventory statistics.
// BUG (security): no authentication — exposes business-sensitive inventory data.
// BUG (architecture): SQL, business logic, and HTTP response all interleaved
// in a single function with no separation of concerns.
func GetInventoryReport(w http.ResponseWriter, r *http.Request) {
	var totalProducts int
	var totalValue float64
	var lowStock int
	var outOfStock int

	err := db.Pool.QueryRow(r.Context(),
		"SELECT COUNT(*) FROM products",
	).Scan(&totalProducts)
	if err != nil {
		http.Error(w, "failed to count products", http.StatusInternalServerError)
		return
	}

	err = db.Pool.QueryRow(r.Context(),
		"SELECT COALESCE(SUM(price * quantity), 0) FROM products",
	).Scan(&totalValue)
	if err != nil {
		http.Error(w, "failed to calculate inventory value", http.StatusInternalServerError)
		return
	}

	// BUG (general): magic number — threshold 10 not explained or configurable
	err = db.Pool.QueryRow(r.Context(),
		"SELECT COUNT(*) FROM products WHERE quantity > 0 AND quantity < 10",
	).Scan(&lowStock)
	if err != nil {
		http.Error(w, "failed to count low stock", http.StatusInternalServerError)
		return
	}

	err = db.Pool.QueryRow(r.Context(),
		"SELECT COUNT(*) FROM products WHERE quantity = 0",
	).Scan(&outOfStock)
	if err != nil {
		http.Error(w, "failed to count out of stock", http.StatusInternalServerError)
		return
	}

	report := InventoryReport{
		TotalProducts: totalProducts,
		TotalValue:    math.Round(totalValue*100) / 100,
		LowStockCount: lowStock,
		OutOfStock:    outOfStock,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(report)
}
