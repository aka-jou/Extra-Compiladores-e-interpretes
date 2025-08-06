package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"

	_ "github.com/go-sql-driver/mysql"
	"github.com/blastrain/vitess-sqlparser/sqlparser"
)

// --- VARIABLES GLOBALES PARA MANEJAR EL ESTADO ---
var (
	db            *sql.DB      // La conexión activa a la base de datos
	dbMutex       sync.RWMutex // Un "candado" para cambiar la conexión de forma segura
	currentDBName string       // El nombre de la base de datos que estamos usando
	serverDB      *sql.DB      // Conexión permanente al servidor (sin DB específica)
)

// --- ESTRUCTURAS DE DATOS ---
type CompileRequest struct {
	SQL string `json:"sql"`
}

type CompileResponse struct {
	Tokens          []string `json:"tokens"`
	SyntaxValid     bool     `json:"syntaxValid"`
	SyntaxError     string   `json:"syntaxError,omitempty"`
	ExecutionResult string   `json:"executionResult"`
	ExecutionError  string   `json:"executionError,omitempty"`
	ActiveDB        string   `json:"activeDB"`
}

type DbSchema struct {
	Name   string   `json:"name"`
	Tables []string `json:"tables"`
}

// --- FUNCIÓN MAIN ---
func main() {
	// Primero establecemos conexión al servidor MySQL (sin base de datos específica)
	err := initServerConnection()
	if err != nil {
		log.Fatalf("Error fatal al conectar al servidor MySQL: %v", err)
	}

	currentDBName = "(ninguna)"
	fmt.Printf("Conexión establecida al servidor MySQL. Base de datos activa: %s\n", currentDBName)

	// Configurar CORS y rutas
	http.HandleFunc("/compile", corsMiddleware(compileHandler))
	http.HandleFunc("/schema", corsMiddleware(schemaHandler))

	fmt.Println("Servidor Go escuchando en http://localhost:8080")
	log.Fatal(http.ListenAndServe(":8080", nil))
}

// --- FUNCIÓN PARA CONECTAR AL SERVIDOR MYSQL ---
func initServerConnection() error {
	// Conexión al servidor MySQL sin especificar base de datos
	dsn := "root:Vagos473@tcp(127.0.0.1:3306)/?parseTime=true"
	serverConn, err := sql.Open("mysql", dsn)
	if err != nil {
		return fmt.Errorf("error al abrir conexión: %v", err)
	}

	if err := serverConn.Ping(); err != nil {
		return fmt.Errorf("error al hacer ping al servidor: %v", err)
	}

	serverDB = serverConn
	db = serverConn // Inicialmente usamos la conexión del servidor
	return nil
}

// --- FUNCIÓN PARA CAMBIAR DE BASE DE DATOS ---
func switchDatabase(dbName string) error {
	dbMutex.Lock()
	defer dbMutex.Unlock()

	// Si ya tenemos una conexión específica a una DB, la cerramos
	if db != nil && db != serverDB {
		db.Close()
	}

	// Creamos nueva conexión a la base de datos específica
	dsn := fmt.Sprintf("root:Vagos473@tcp(127.0.0.1:3306)/%s?parseTime=true", dbName)
	newDb, err := sql.Open("mysql", dsn)
	if err != nil {
		db = serverDB // Volvemos a usar la conexión del servidor
		return fmt.Errorf("error al crear conexión a la base de datos: %v", err)
	}

	if err := newDb.Ping(); err != nil {
		newDb.Close()
		db = serverDB // Volvemos a usar la conexión del servidor
		return fmt.Errorf("no se puede conectar a la base de datos '%s': %v", dbName, err)
	}

	// Si todo fue exitoso, actualizamos las variables globales
	db = newDb
	currentDBName = dbName
	fmt.Printf("Cambiado a la base de datos: %s\n", dbName)
	return nil
}

// --- MIDDLEWARE PARA CORS ---
func corsMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		
		next(w, r)
	}
}

// --- HANDLER PRINCIPAL ---
func compileHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Método no permitido", http.StatusMethodNotAllowed)
		return
	}

	var req CompileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Error al decodificar JSON: "+err.Error(), http.StatusBadRequest)
		return
	}

	response := CompileResponse{}
	response.Tokens, _ = tokenizeSQL(req.SQL)

	trimmedSQL := strings.TrimSpace(req.SQL)
	if trimmedSQL == "" {
		response.SyntaxError = "Consulta SQL vacía"
		response.ActiveDB = currentDBName
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
		return
	}

	upperSQL := strings.ToUpper(trimmedSQL)

	// --- MANEJO DE COMANDOS ESPECÍFICOS ---
	if strings.HasPrefix(upperSQL, "USE ") {
		handleUseCommand(trimmedSQL, &response)
	} else if strings.HasPrefix(upperSQL, "CREATE DATABASE") || strings.HasPrefix(upperSQL, "CREATE SCHEMA") {
		handleCreateDatabaseCommand(trimmedSQL, &response)
	} else if strings.HasPrefix(upperSQL, "DROP DATABASE") || strings.HasPrefix(upperSQL, "DROP SCHEMA") {
		handleDropDatabaseCommand(trimmedSQL, &response)
	} else if strings.HasPrefix(upperSQL, "SHOW DATABASES") || strings.HasPrefix(upperSQL, "SHOW SCHEMAS") {
		handleShowDatabasesCommand(&response)
	} else {
		handleGeneralSQLCommand(trimmedSQL, &response)
	}

	response.ActiveDB = currentDBName
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// --- MANEJO DEL COMANDO USE ---
func handleUseCommand(sql string, response *CompileResponse) {
	parts := strings.Fields(sql)
	if len(parts) < 2 {
		response.SyntaxError = "Comando USE incompleto. Uso: USE nombre_base_de_datos"
		return
	}

	dbName := strings.Trim(parts[1], "`\"';")
	if dbName == "" {
		response.SyntaxError = "Nombre de base de datos inválido"
		return
	}

	err := switchDatabase(dbName)
	if err != nil {
		response.ExecutionError = fmt.Sprintf("Error al usar la base de datos '%s': %v", dbName, err)
	} else {
		response.ExecutionResult = fmt.Sprintf("Ahora estás usando la base de datos '%s'", dbName)
	}
	response.SyntaxValid = true
}

// --- MANEJO DEL COMANDO CREATE DATABASE ---
func handleCreateDatabaseCommand(sql string, response *CompileResponse) {
	dbMutex.RLock()
	defer dbMutex.RUnlock()

	_, err := serverDB.Exec(sql)
	if err != nil {
		response.ExecutionError = fmt.Sprintf("Error al crear la base de datos: %v", err)
	} else {
		response.ExecutionResult = "Base de datos creada exitosamente"
	}
	response.SyntaxValid = true
}

// --- MANEJO DEL COMANDO DROP DATABASE ---
func handleDropDatabaseCommand(sql string, response *CompileResponse) {
	parts := strings.Fields(sql)
	if len(parts) < 3 {
		response.SyntaxError = "Comando DROP DATABASE incompleto"
		return
	}

	dbName := strings.Trim(parts[2], "`\"';")
	
	dbMutex.Lock()
	defer dbMutex.Unlock()

	// Si estamos intentando eliminar la base de datos activa, cambiamos a ninguna
	if dbName == currentDBName {
		if db != nil && db != serverDB {
			db.Close()
		}
		db = serverDB
		currentDBName = "(ninguna)"
	}

	_, err := serverDB.Exec(sql)
	if err != nil {
		response.ExecutionError = fmt.Sprintf("Error al eliminar la base de datos: %v", err)
	} else {
		response.ExecutionResult = fmt.Sprintf("Base de datos '%s' eliminada exitosamente", dbName)
	}
	response.SyntaxValid = true
}

// --- MANEJO DEL COMANDO SHOW DATABASES ---
func handleShowDatabasesCommand(response *CompileResponse) {
	dbMutex.RLock()
	defer dbMutex.RUnlock()

	rows, err := serverDB.Query("SHOW DATABASES")
	if err != nil {
		response.ExecutionError = fmt.Sprintf("Error al mostrar bases de datos: %v", err)
		return
	}
	defer rows.Close()

	var databases []string
	for rows.Next() {
		var dbName string
		if err := rows.Scan(&dbName); err != nil {
			continue
		}
		// Filtrar bases de datos del sistema si se desea
		if dbName != "information_schema" && dbName != "mysql" && 
		   dbName != "performance_schema" && dbName != "sys" {
			databases = append(databases, dbName)
		}
	}

	if len(databases) > 0 {
		response.ExecutionResult = fmt.Sprintf("Bases de datos disponibles: %s", strings.Join(databases, ", "))
	} else {
		response.ExecutionResult = "No hay bases de datos de usuario disponibles"
	}
	response.SyntaxValid = true
}

// --- MANEJO DE COMANDOS SQL GENERALES ---
func handleGeneralSQLCommand(sql string, response *CompileResponse) {
	dbMutex.RLock()
	defer dbMutex.RUnlock()

	if currentDBName == "(ninguna)" {
		response.ExecutionError = "No hay una base de datos seleccionada. Usa 'USE nombre_base_de_datos' para seleccionar una"
		response.SyntaxValid = true
		return
	}

	// Determinar si es una consulta SELECT o un comando de modificación
	upperSQL := strings.ToUpper(strings.TrimSpace(sql))
	if strings.HasPrefix(upperSQL, "SELECT") || strings.HasPrefix(upperSQL, "SHOW") || strings.HasPrefix(upperSQL, "DESCRIBE") || strings.HasPrefix(upperSQL, "DESC") {
		handleSelectQuery(sql, response)
	} else {
		handleModifyQuery(sql, response)
	}
}

// --- MANEJO DE CONSULTAS SELECT ---
func handleSelectQuery(sql string, response *CompileResponse) {
	rows, err := db.Query(sql)
	if err != nil {
		response.ExecutionError = fmt.Sprintf("Error en la consulta: %v", err)
		response.SyntaxValid = true
		return
	}
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		response.ExecutionError = fmt.Sprintf("Error al obtener columnas: %v", err)
		response.SyntaxValid = true
		return
	}

	var results []map[string]interface{}
	for rows.Next() {
		values := make([]interface{}, len(columns))
		valuePtrs := make([]interface{}, len(columns))
		for i := range columns {
			valuePtrs[i] = &values[i]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			continue
		}

		row := make(map[string]interface{})
		for i, col := range columns {
			val := values[i]
			if b, ok := val.([]byte); ok {
				row[col] = string(b)
			} else {
				row[col] = val
			}
		}
		results = append(results, row)
	}

	resultsJSON, _ := json.MarshalIndent(results, "", "  ")
	response.ExecutionResult = fmt.Sprintf("Consulta ejecutada exitosamente en '%s':\n%s", currentDBName, string(resultsJSON))
	response.SyntaxValid = true
}

// --- MANEJO DE COMANDOS DE MODIFICACIÓN ---
func handleModifyQuery(sql string, response *CompileResponse) {
	result, err := db.Exec(sql)
	if err != nil {
		response.ExecutionError = fmt.Sprintf("Error al ejecutar comando: %v", err)
		response.SyntaxValid = true
		return
	}

	rowsAffected, _ := result.RowsAffected()
	response.ExecutionResult = fmt.Sprintf("Comando ejecutado exitosamente en '%s'. Filas afectadas: %d", currentDBName, rowsAffected)
	response.SyntaxValid = true
}

// --- HANDLER PARA ESQUEMAS ---
func schemaHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, "Método no permitido", http.StatusMethodNotAllowed)
		return
	}

	dbMutex.RLock()
	defer dbMutex.RUnlock()

	rows, err := serverDB.Query("SHOW DATABASES")
	if err != nil {
		http.Error(w, "Error al obtener bases de datos: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var schemas []DbSchema
	for rows.Next() {
		var dbName string
		if err := rows.Scan(&dbName); err != nil {
			continue
		}

		// Filtrar bases de datos del sistema
		if dbName == "information_schema" || dbName == "mysql" || 
		   dbName == "performance_schema" || dbName == "sys" {
			continue
		}

		currentSchema := DbSchema{Name: dbName, Tables: []string{}}
		
		// Obtener tablas de esta base de datos
		tableQuery := fmt.Sprintf("SHOW TABLES FROM `%s`", dbName)
		tableRows, err := serverDB.Query(tableQuery)
		if err != nil {
			// Si no podemos acceder a las tablas, agregamos la DB sin tablas
			schemas = append(schemas, currentSchema)
			continue
		}

		for tableRows.Next() {
			var tableName string
			if err := tableRows.Scan(&tableName); err != nil {
				continue
			}
			currentSchema.Tables = append(currentSchema.Tables, tableName)
		}
		tableRows.Close()

		schemas = append(schemas, currentSchema)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(schemas)
}

// --- TOKENIZADOR SQL ---
func tokenizeSQL(sql string) ([]string, error) {
	var tokens []string
	tokenizer := sqlparser.NewStringTokenizer(sql)
	
	for {
		tokenType, tokenValue := tokenizer.Scan()
		if tokenType == 0 {
			break
		}
		tokens = append(tokens, string(tokenValue))
	}
	
	return tokens, nil
}