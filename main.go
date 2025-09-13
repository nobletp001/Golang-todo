package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Model
type Todo struct {
	ID        primitive.ObjectID `json:"id,omitempty" bson:"_id,omitempty"`
	Title     string             `json:"title" bson:"title"`
	Completed bool               `json:"completed" bson:"completed"`
}

// Global collection handle
var todoCol *mongo.Collection

func main() {
	_ = godotenv.Load(".env")

	uri := os.Getenv("MONGO_DB_URL")
	if uri == "" {
		// Fallback (local dev). For Atlas, prefer: mongodb+srv://user:pass@cluster.xxxx.mongodb.net/?retryWrites=true&w=majority
		uri = "mongodb://localhost:27017"
	}

	// ---- Robust Mongo connection (Atlas-friendly) ----
	// Use a longer timeout for initial topology discovery.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// For Atlas clusters, set Server API v1 to avoid negotiation issues.
	serverAPI := options.ServerAPI(options.ServerAPIVersion1)
	clientOpts := options.Client().
		ApplyURI(uri).
		SetServerAPIOptions(serverAPI).
		SetConnectTimeout(30 * time.Second).
		SetSocketTimeout(30 * time.Second)

	client, err := mongo.Connect(ctx, clientOpts)
	if err != nil {
		log.Fatal("Mongo connect error:", err)
	}
	// Always disconnect on exit.
	defer func() { _ = client.Disconnect(context.Background()) }()

	if err := client.Ping(ctx, nil); err != nil {
		log.Fatal("Mongo ping error:", err)
	}
	log.Println("✅ Connected to MongoDB")

	// Choose DB & collection
	dbName := os.Getenv("MONGO_DB_NAME")
	if dbName == "" {
		dbName = "golang_db"
	}
	todoCol = client.Database(dbName).Collection("todos")

	// Fiber v3 app
	app := fiber.New()

	app.Get("/health", health)
	app.Get("/todos", getTodos)
	app.Get("/todo/:id", getTodoByID)
	app.Post("/todo", createTodo)
	app.Patch("/todo/:id", updateTodo)
	app.Delete("/todo/:id", deleteTodo)

	// Graceful shutdown on SIGINT/SIGTERM
	go func() {
		port := os.Getenv("PORT")
		if port == "" {
			port = "3000"
		}
		if err := app.Listen("0.0.0.0:" + port); err != nil {
			log.Fatal("Server error:", err)
		}
	}()
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit
	_ = app.Shutdown()
	log.Println("🛑 Server stopped gracefully")
}

// -------- Handlers --------

func health(c fiber.Ctx) error {
	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status": "ok",
		"db":     "connected",
	})
}

func getTodos(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cur, err := todoCol.Find(ctx, bson.M{})
	if err != nil {
		return jsonErr(c, fiber.StatusInternalServerError, "failed to query todos")
	}
	defer cur.Close(ctx)

	todos := make([]Todo, 0)
	if err := cur.All(ctx, &todos); err != nil {
		return jsonErr(c, fiber.StatusInternalServerError, "failed to decode todos")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status": "success",
		"data":   todos, // [] when empty
	})
}

func getTodoByID(c fiber.Ctx) error {
	idHex := c.Params("id")
	id, err := primitive.ObjectIDFromHex(idHex)
	if err != nil {
		return jsonErr(c, fiber.StatusBadRequest, "invalid id")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var todo Todo
	if err := todoCol.FindOne(ctx, bson.M{"_id": id}).Decode(&todo); err != nil {
		if err == mongo.ErrNoDocuments {
			return jsonErr(c, fiber.StatusNotFound, "todo not found")
		}
		return jsonErr(c, fiber.StatusInternalServerError, "failed to fetch todo")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status": "success",
		"data":   todo,
	})
}

func createTodo(c fiber.Ctx) error {
	var body struct {
		Title     string `json:"title"`
		Completed *bool  `json:"completed"` // optional on create
	}
	if err := c.Bind().JSON(&body); err != nil {
		return jsonErr(c, fiber.StatusBadRequest, "invalid JSON body")
	}
	if strings.TrimSpace(body.Title) == "" {
		return jsonErr(c, fiber.StatusBadRequest, "`title` is required")
	}

	doc := Todo{
		Title:     body.Title,
		Completed: false,
	}
	if body.Completed != nil {
		doc.Completed = *body.Completed
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := todoCol.InsertOne(ctx, doc)
	if err != nil {
		return jsonErr(c, fiber.StatusInternalServerError, "failed to create todo")
	}
	if oid, ok := res.InsertedID.(primitive.ObjectID); ok {
		doc.ID = oid
	}

	return c.Status(fiber.StatusCreated).JSON(fiber.Map{
		"status": "success",
		"data":   doc,
	})
}

func updateTodo(c fiber.Ctx) error {
	idHex := c.Params("id")
	id, err := primitive.ObjectIDFromHex(idHex)
	if err != nil {
		return jsonErr(c, fiber.StatusBadRequest, "invalid id")
	}

	// Validate types explicitly and allow partial updates
	var raw map[string]interface{}
	if err := c.Bind().JSON(&raw); err != nil {
		return jsonErr(c, fiber.StatusBadRequest, "invalid JSON body")
	}

	set := bson.M{}
	if v, ok := raw["title"]; ok {
		s, ok := v.(string)
		if !ok {
			return jsonErr(c, fiber.StatusBadRequest, "`title` must be a string")
		}
		if strings.TrimSpace(s) == "" {
			return jsonErr(c, fiber.StatusBadRequest, "`title` cannot be empty")
		}
		set["title"] = s
	}
	if v, ok := raw["completed"]; ok {
		b, ok := v.(bool)
		if !ok {
			return jsonErr(c, fiber.StatusBadRequest, "`completed` must be a boolean (true/false)")
		}
		set["completed"] = b
	}

	if len(set) == 0 {
		return jsonErr(c, fiber.StatusBadRequest, "no valid fields to update")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = todoCol.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": set})
	if err != nil {
		return jsonErr(c, fiber.StatusInternalServerError, "failed to update todo")
	}

	// Return updated doc
	var updated Todo
	if err := todoCol.FindOne(ctx, bson.M{"_id": id}).Decode(&updated); err != nil {
		return jsonErr(c, fiber.StatusInternalServerError, "failed to fetch updated todo")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status": "success",
		"data":   updated,
	})
}

func deleteTodo(c fiber.Ctx) error {
	idHex := c.Params("id")
	id, err := primitive.ObjectIDFromHex(idHex)
	if err != nil {
		return jsonErr(c, fiber.StatusBadRequest, "invalid id")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := todoCol.DeleteOne(ctx, bson.M{"_id": id})
	if err != nil {
		return jsonErr(c, fiber.StatusInternalServerError, "failed to delete todo")
	}
	if res.DeletedCount == 0 {
		return jsonErr(c, fiber.StatusNotFound, "todo not found")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status":  "success",
		"message": "todo deleted",
	})
}

// -------- Helpers --------

func jsonErr(c fiber.Ctx, status int, msg string) error {
	return c.Status(status).JSON(fiber.Map{
		"status":  "error",
		"message": msg,
	})
}
