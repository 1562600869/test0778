package main

import (
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

var db *sql.DB

func main() {
	port := flag.Int("port", 4100, "server port")
	flag.Parse()

	var err error
	db, err = sql.Open("sqlite3", "./leather.db?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	initSchema()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/orders", ordersHandler)
	mux.HandleFunc("/api/orders/", orderDetailHandler)
	mux.HandleFunc("/api/progress/", progressHandler)
	mux.HandleFunc("/api/materials/", materialsHandler)
	mux.HandleFunc("/api/delivery/", deliveryHandler)
	mux.HandleFunc("/api/stats/monthly", statsHandler)

	fs := http.FileServer(http.Dir("./static"))
	mux.Handle("/", fs)

	addr := fmt.Sprintf(":%d", *port)
	log.Printf("手工皮具工作室管理系统启动于 http://localhost%s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func initSchema() {
	schema := `
	CREATE TABLE IF NOT EXISTS orders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		customer_name TEXT NOT NULL,
		contact TEXT NOT NULL DEFAULT '',
		product_type TEXT NOT NULL DEFAULT '其他',
		custom_req TEXT NOT NULL DEFAULT '',
		deposit INTEGER NOT NULL DEFAULT 0,
		balance INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT (datetime('now','localtime')),
		updated_at DATETIME NOT NULL DEFAULT (datetime('now','localtime'))
	);
	CREATE TABLE IF NOT EXISTS progress (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		order_id INTEGER NOT NULL,
		stage TEXT NOT NULL,
		completed_at DATETIME,
		UNIQUE(order_id, stage),
		FOREIGN KEY(order_id) REFERENCES orders(id) ON DELETE CASCADE
	);
	CREATE TABLE IF NOT EXISTS materials (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		order_id INTEGER NOT NULL,
		color TEXT NOT NULL DEFAULT '',
		thickness TEXT NOT NULL DEFAULT '',
		quantity TEXT NOT NULL DEFAULT '',
		FOREIGN KEY(order_id) REFERENCES orders(id) ON DELETE CASCADE
	);
	CREATE TABLE IF NOT EXISTS deliveries (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		order_id INTEGER NOT NULL UNIQUE,
		delivered_at DATETIME NOT NULL DEFAULT (datetime('now','localtime')),
		balance_paid INTEGER NOT NULL DEFAULT 0,
		FOREIGN KEY(order_id) REFERENCES orders(id) ON DELETE CASCADE
	);
	`
	_, err := db.Exec(schema)
	if err != nil {
		log.Fatal("Schema init error: ", err)
	}
}

func ordersHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		listOrders(w, r)
	case http.MethodPost:
		createOrder(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func listOrders(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Query(`
		SELECT o.id, o.customer_name, o.contact, o.product_type, o.custom_req,
			o.deposit, o.balance, o.created_at, o.updated_at,
			COALESCE(d.balance_paid, 0) as balance_paid,
			CASE WHEN d.id IS NOT NULL THEN 1 ELSE 0 END as delivered
		FROM orders o
		LEFT JOIN deliveries d ON d.order_id = o.id
		ORDER BY o.created_at DESC
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()

	type Order struct {
		ID          int    `json:"id"`
		CustName    string `json:"customer_name"`
		Contact     string `json:"contact"`
		ProdType    string `json:"product_type"`
		CustomReq   string `json:"custom_req"`
		Deposit     int    `json:"deposit"`
		Balance     int    `json:"balance"`
		CreatedAt   string `json:"created_at"`
		UpdatedAt   string `json:"updated_at"`
		BalancePaid int    `json:"balance_paid"`
		Delivered   bool   `json:"delivered"`
	}

	var orders []Order
	for rows.Next() {
		var o Order
		var delivered int
		err := rows.Scan(&o.ID, &o.CustName, &o.Contact, &o.ProdType, &o.CustomReq,
			&o.Deposit, &o.Balance, &o.CreatedAt, &o.UpdatedAt, &o.BalancePaid, &delivered)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		o.Delivered = delivered == 1
		orders = append(orders, o)
	}
	if orders == nil {
		orders = []Order{}
	}
	writeJSON(w, http.StatusOK, orders)
}

func createOrder(w http.ResponseWriter, r *http.Request) {
	var input struct {
		CustName  string `json:"customer_name"`
		Contact   string `json:"contact"`
		ProdType  string `json:"product_type"`
		CustomReq string `json:"custom_req"`
		Deposit   int    `json:"deposit"`
		Balance   int    `json:"balance"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	validTypes := map[string]bool{"钱包": true, "皮带": true, "包": true, "名片夹": true, "其他": true}
	if !validTypes[input.ProdType] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的产品类型，必须是：钱包、皮带、包、名片夹、其他"})
		return
	}

	if input.Deposit < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "定金不能为负数"})
		return
	}
	if input.Balance < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "尾款不能为负数"})
		return
	}

	result, err := db.Exec(`
		INSERT INTO orders (customer_name, contact, product_type, custom_req, deposit, balance)
		VALUES (?, ?, ?, ?, ?, ?)`,
		input.CustName, input.Contact, input.ProdType, input.CustomReq, input.Deposit, input.Balance)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	id, _ := result.LastInsertId()
	writeJSON(w, http.StatusCreated, map[string]int64{"id": id})
}

func orderDetailHandler(w http.ResponseWriter, r *http.Request) {
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 2 {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	id, err := strconv.Atoi(pathParts[1])
	if err != nil {
		http.Error(w, "Invalid ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		getOrder(w, r, id)
	case http.MethodPut:
		updateOrder(w, r, id)
	case http.MethodDelete:
		deleteOrder(w, r, id)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func getOrder(w http.ResponseWriter, r *http.Request, id int) {
	type Stage struct {
		Stage       string  `json:"stage"`
		CompletedAt *string `json:"completed_at"`
	}
	type Material struct {
		ID        int    `json:"id"`
		Color     string `json:"color"`
		Thickness string `json:"thickness"`
		Quantity  string `json:"quantity"`
	}
	type OrderDetail struct {
		ID          int        `json:"id"`
		CustName    string     `json:"customer_name"`
		Contact     string     `json:"contact"`
		ProdType    string     `json:"product_type"`
		CustomReq   string     `json:"custom_req"`
		Deposit     int        `json:"deposit"`
		Balance     int        `json:"balance"`
		CreatedAt   string     `json:"created_at"`
		UpdatedAt   string     `json:"updated_at"`
		BalancePaid int        `json:"balance_paid"`
		Delivered   bool       `json:"delivered"`
		DeliveredAt string     `json:"delivered_at"`
		Progress    []Stage    `json:"progress"`
		Materials   []Material `json:"materials"`
	}

	var o OrderDetail
	var delivered int
	var deliveredAt sql.NullString
	err := db.QueryRow(`
		SELECT o.id, o.customer_name, o.contact, o.product_type, o.custom_req,
			o.deposit, o.balance, o.created_at, o.updated_at,
			COALESCE(d.balance_paid, 0), CASE WHEN d.id IS NOT NULL THEN 1 ELSE 0 END,
			d.delivered_at
		FROM orders o
		LEFT JOIN deliveries d ON d.order_id = o.id
		WHERE o.id = ?`, id).Scan(
		&o.ID, &o.CustName, &o.Contact, &o.ProdType, &o.CustomReq,
		&o.Deposit, &o.Balance, &o.CreatedAt, &o.UpdatedAt,
		&o.BalancePaid, &delivered, &deliveredAt)
	if err == sql.ErrNoRows {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Order not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	o.Delivered = delivered == 1
	if deliveredAt.Valid {
		o.DeliveredAt = deliveredAt.String
	}

	progRows, err := db.Query(`SELECT stage, completed_at FROM progress WHERE order_id = ? ORDER BY id`, id)
	if err == nil {
		defer progRows.Close()
		for progRows.Next() {
			var s Stage
			var ca sql.NullString
			progRows.Scan(&s.Stage, &ca)
			if ca.Valid {
				s.CompletedAt = &ca.String
			}
			o.Progress = append(o.Progress, s)
		}
	}
	if o.Progress == nil {
		o.Progress = []Stage{}
	}

	matRows, err := db.Query(`SELECT id, color, thickness, quantity FROM materials WHERE order_id = ? ORDER BY id`, id)
	if err == nil {
		defer matRows.Close()
		for matRows.Next() {
			var m Material
			matRows.Scan(&m.ID, &m.Color, &m.Thickness, &m.Quantity)
			o.Materials = append(o.Materials, m)
		}
	}
	if o.Materials == nil {
		o.Materials = []Material{}
	}

	writeJSON(w, http.StatusOK, o)
}

func updateOrder(w http.ResponseWriter, r *http.Request, id int) {
	var input struct {
		CustName  string `json:"customer_name"`
		Contact   string `json:"contact"`
		ProdType  string `json:"product_type"`
		CustomReq string `json:"custom_req"`
		Deposit   int    `json:"deposit"`
		Balance   int    `json:"balance"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	validTypes := map[string]bool{"钱包": true, "皮带": true, "包": true, "名片夹": true, "其他": true}
	if !validTypes[input.ProdType] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的产品类型，必须是：钱包、皮带、包、名片夹、其他"})
		return
	}

	if input.Deposit < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "定金不能为负数"})
		return
	}
	if input.Balance < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "尾款不能为负数"})
		return
	}

	_, err := db.Exec(`
		UPDATE orders SET customer_name=?, contact=?, product_type=?, custom_req=?,
			deposit=?, balance=?, updated_at=datetime('now','localtime') WHERE id=?`,
		input.CustName, input.Contact, input.ProdType, input.CustomReq,
		input.Deposit, input.Balance, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func deleteOrder(w http.ResponseWriter, r *http.Request, id int) {
	_, err := db.Exec(`DELETE FROM orders WHERE id=?`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func progressHandler(w http.ResponseWriter, r *http.Request) {
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 2 {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	id, err := strconv.Atoi(pathParts[1])
	if err != nil {
		http.Error(w, "Invalid ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		listProgress(w, id)
	case http.MethodPost:
		toggleProgress(w, r, id)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func listProgress(w http.ResponseWriter, orderID int) {
	rows, err := db.Query(`SELECT stage, completed_at FROM progress WHERE order_id = ? ORDER BY id`, orderID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()

	type Stage struct {
		Stage       string  `json:"stage"`
		CompletedAt *string `json:"completed_at"`
	}
	var stages []Stage
	for rows.Next() {
		var s Stage
		var ca sql.NullString
		rows.Scan(&s.Stage, &ca)
		if ca.Valid {
			s.CompletedAt = &ca.String
		}
		stages = append(stages, s)
	}

	allStages := []string{"打版", "裁皮", "缝制", "打磨", "收尾"}
	stageMap := map[string]*string{}
	for i := range stages {
		stageMap[stages[i].Stage] = stages[i].CompletedAt
	}

	var result []Stage
	for _, s := range allStages {
		entry := Stage{Stage: s, CompletedAt: nil}
		if ca, ok := stageMap[s]; ok {
			entry.CompletedAt = ca
		}
		result = append(result, entry)
	}
	writeJSON(w, http.StatusOK, result)
}

func toggleProgress(w http.ResponseWriter, r *http.Request, orderID int) {
	var input struct {
		Stage string `json:"stage"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	validStages := map[string]bool{"打版": true, "裁皮": true, "缝制": true, "打磨": true, "收尾": true}
	if !validStages[input.Stage] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的制作阶段，必须是：打版、裁皮、缝制、打磨、收尾"})
		return
	}

	var completedAt sql.NullString
	err := db.QueryRow(`SELECT completed_at FROM progress WHERE order_id=? AND stage=?`, orderID, input.Stage).Scan(&completedAt)
	if err == sql.ErrNoRows {
		_, err = db.Exec(`INSERT INTO progress (order_id, stage, completed_at) VALUES (?, ?, datetime('now','localtime'))`, orderID, input.Stage)
	} else if err == nil && !completedAt.Valid {
		_, err = db.Exec(`UPDATE progress SET completed_at=datetime('now','localtime') WHERE order_id=? AND stage=?`, orderID, input.Stage)
	} else if err == nil && completedAt.Valid {
		_, err = db.Exec(`UPDATE progress SET completed_at=NULL WHERE order_id=? AND stage=?`, orderID, input.Stage)
	}

	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	_, _ = db.Exec(`UPDATE orders SET updated_at=datetime('now','localtime') WHERE id=?`, orderID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func materialsHandler(w http.ResponseWriter, r *http.Request) {
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 2 {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	id, err := strconv.Atoi(pathParts[1])
	if err != nil {
		http.Error(w, "Invalid ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		listMaterials(w, id)
	case http.MethodPost:
		addMaterial(w, r, id)
	case http.MethodDelete:
		deleteMaterial(w, r, id)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func listMaterials(w http.ResponseWriter, orderID int) {
	rows, err := db.Query(`SELECT id, color, thickness, quantity FROM materials WHERE order_id = ? ORDER BY id`, orderID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()

	type Material struct {
		ID        int    `json:"id"`
		Color     string `json:"color"`
		Thickness string `json:"thickness"`
		Quantity  string `json:"quantity"`
	}
	var materials []Material
	for rows.Next() {
		var m Material
		rows.Scan(&m.ID, &m.Color, &m.Thickness, &m.Quantity)
		materials = append(materials, m)
	}
	if materials == nil {
		materials = []Material{}
	}
	writeJSON(w, http.StatusOK, materials)
}

func addMaterial(w http.ResponseWriter, r *http.Request, orderID int) {
	var input struct {
		Color     string `json:"color"`
		Thickness string `json:"thickness"`
		Quantity  string `json:"quantity"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	result, err := db.Exec(`INSERT INTO materials (order_id, color, thickness, quantity) VALUES (?, ?, ?, ?)`,
		orderID, input.Color, input.Thickness, input.Quantity)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	newID, _ := result.LastInsertId()
	writeJSON(w, http.StatusCreated, map[string]int64{"id": newID})
}

func deleteMaterial(w http.ResponseWriter, r *http.Request, orderID int) {
	matIDStr := r.URL.Query().Get("material_id")
	if matIDStr == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "material_id required"})
		return
	}
	matID, err := strconv.Atoi(matIDStr)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid material_id"})
		return
	}

	_, err = db.Exec(`DELETE FROM materials WHERE id=? AND order_id=?`, matID, orderID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func deliveryHandler(w http.ResponseWriter, r *http.Request) {
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 2 {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	id, err := strconv.Atoi(pathParts[1])
	if err != nil {
		http.Error(w, "Invalid ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		getDelivery(w, id)
	case http.MethodPost:
		markDelivered(w, r, id)
	case http.MethodPut:
		updateDelivery(w, r, id)
	case http.MethodDelete:
		cancelDelivery(w, id)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func getDelivery(w http.ResponseWriter, orderID int) {
	var d struct {
		ID          int    `json:"id"`
		OrderID     int    `json:"order_id"`
		DeliveredAt string `json:"delivered_at"`
		BalancePaid int    `json:"balance_paid"`
	}
	err := db.QueryRow(`SELECT id, order_id, delivered_at, balance_paid FROM deliveries WHERE order_id=?`, orderID).
		Scan(&d.ID, &d.OrderID, &d.DeliveredAt, &d.BalancePaid)
	if err == sql.ErrNoRows {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func markDelivered(w http.ResponseWriter, r *http.Request, orderID int) {
	var input struct {
		BalancePaid int `json:"balance_paid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		input.BalancePaid = 0
	}

	_, err := db.Exec(`INSERT OR REPLACE INTO deliveries (order_id, delivered_at, balance_paid) VALUES (?, datetime('now','localtime'), ?)`,
		orderID, input.BalancePaid)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "delivered"})
}

func updateDelivery(w http.ResponseWriter, r *http.Request, orderID int) {
	var input struct {
		BalancePaid int `json:"balance_paid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	_, err := db.Exec(`UPDATE deliveries SET balance_paid=? WHERE order_id=?`, input.BalancePaid, orderID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func cancelDelivery(w http.ResponseWriter, orderID int) {
	_, err := db.Exec(`DELETE FROM deliveries WHERE order_id=?`, orderID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

func statsHandler(w http.ResponseWriter, r *http.Request) {
	month := r.URL.Query().Get("month")
	if month == "" {
		month = time.Now().Format("2006-01")
	}

	type Stats struct {
		Month       string `json:"month"`
		OrderCount  int    `json:"order_count"`
		TotalCents  int    `json:"total_cents"`
		DepositSum  int    `json:"deposit_sum"`
		BalanceSum  int    `json:"balance_paid_sum"`
	}

	var s Stats
	s.Month = month

	err := db.QueryRow(`
		SELECT COUNT(*),
			COALESCE(SUM(o.deposit), 0),
			COALESCE(SUM(CASE WHEN d.balance_paid = 1 THEN o.balance ELSE 0 END), 0)
		FROM orders o
		LEFT JOIN deliveries d ON d.order_id = o.id
		WHERE strftime('%Y-%m', o.created_at) = ?`, month).Scan(&s.OrderCount, &s.DepositSum, &s.BalanceSum)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.TotalCents = s.DepositSum + s.BalanceSum
	writeJSON(w, http.StatusOK, s)
}

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func init() {
	if _, err := os.Stat("./static"); os.IsNotExist(err) {
		os.MkdirAll("./static", 0755)
	}
}
