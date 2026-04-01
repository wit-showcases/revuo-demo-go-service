# Inventory Service

A demo Go REST API for inventory management built with Chi router and PostgreSQL.

## Tech Stack

- **Go 1.22** with Chi v5 router
- **PostgreSQL** via pgx v5 driver
- **JWT** authentication via golang-jwt

## Getting Started

```bash
# Set environment variables
export DATABASE_URL="postgres://postgres:password@localhost:5432/inventory?sslmode=disable"
export JWT_SECRET="your-secret-key"
export PORT="8080"

# Run the server
go run main.go
```

## API Endpoints

| Method | Path | Description |
|--------|------|-------------|
| GET | /health | Health check |
| GET | /api/products | List products |
| POST | /api/products | Create product |
| GET | /api/products/{id} | Get product |
| GET | /api/orders | List orders |
| POST | /api/orders | Create order |
| GET | /api/orders/{id} | Get order |

## Project Structure

```
.
├── main.go
├── internal/
│   ├── models/      # Data structures
│   ├── db/          # Database connection
│   ├── handlers/    # HTTP handlers
│   └── middleware/   # Auth middleware
└── go.mod
```
