// main.go
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v3"
	jwtlib "github.com/golang-jwt/jwt/v5"
	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/crypto/bcrypt"
)

/* =========================
   Models
========================= */

type Todo struct {
	ID        primitive.ObjectID `json:"id,omitempty" bson:"_id,omitempty"`
	Title     string             `json:"title" bson:"title"`
	Completed bool               `json:"completed" bson:"completed"`
}

type User struct {
	ID       primitive.ObjectID `json:"id,omitempty" bson:"_id,omitempty"`
	Email    string             `json:"email" bson:"email"`
	Password string             `json:"-" bson:"password"`
}

/* =========================
   Globals (Mongo handles)
========================= */

var (
	todoCol *mongo.Collection
	userCol *mongo.Collection
)

/* =========================
   main
========================= */

func main() {
	_ = godotenv.Load(".env")

	uri := os.Getenv("MONGO_DB_URL")
	if uri == "" {
		uri = "mongodb://localhost:27017"
	}
	dbName := os.Getenv("MONGO_DB_NAME")
	if dbName == "" {
		dbName = "golang_db"
	}
	jwtSecret := os.Getenv("JWT_SECRET")
	if jwtSecret == "" {
		jwtSecret = "dev-secret" // local fallback only
	}

	// --- Mongo connect (Atlas-friendly) ---
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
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
	defer func() { _ = client.Disconnect(context.Background()) }()
	if err := client.Ping(ctx, nil); err != nil {
		log.Fatal("Mongo ping error:", err)
	}
	log.Println("✅ Connected to MongoDB")

	// DB & collections
	db := client.Database(dbName)
	todoCol = db.Collection("todos")
	userCol = db.Collection("users")

	// ensure unique email (best-effort)
	_, _ = userCol.Indexes().CreateOne(context.Background(), mongo.IndexModel{
		Keys:    bson.D{{Key: "email", Value: 1}},
		Options: options.Index().SetUnique(true),
	})

	// --- Fiber app with simple error handler ---
	app := fiber.New(fiber.Config{
		ErrorHandler: func(c fiber.Ctx, err error) error {
			code := fiber.StatusInternalServerError
			if e, ok := err.(*fiber.Error); ok {
				code = e.Code
			}
			return c.Status(code).JSON(fiber.Map{"status": "error", "message": err.Error()})
		},
	})

	// --- Public routes ---
	app.Get("/health", health)
	app.Post("/auth/register", register)
	app.Post("/auth/login", login(jwtSecret))

	// --- Protect ALL /api/* paths with JWT ---
	// This ensures missing/invalid tokens yield 401 before route matching.
	app.Use("/api", JWTMiddleware(jwtSecret))

	// --- /api routes (require JWT) ---
	api := app.Group("/api")
	api.Get("/me", me)

	// Todos (secured)
	api.Get("/todos", getTodos)
	api.Get("/todo/:id", getTodoByID)
	api.Post("/todo", createTodo)
	api.Patch("/todo/:id", updateTodo)
	api.Delete("/todo/:id", deleteTodo)

	// Optional: JSON 404 for unknown /api paths AFTER a valid token
	api.All("/*", func(c fiber.Ctx) error {
		return jsonErr(c, fiber.StatusNotFound, "not found")
	})

	// --- Start + graceful shutdown ---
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

/* =========================
   JWT (custom middleware)
========================= */

func JWTMiddleware(secret string) fiber.Handler {
	return func(c fiber.Ctx) error {
		auth := c.Get("Authorization")
		if auth == "" || !strings.HasPrefix(auth, "Bearer ") {
			return unauthorized(c, "missing bearer token")
		}
		tokenString := strings.TrimSpace(auth[len("Bearer "):])
		if tokenString == "" {
			return unauthorized(c, "empty token")
		}

		token, err := jwtlib.Parse(tokenString, func(t *jwtlib.Token) (interface{}, error) {
			// only allow HS256
			if _, ok := t.Method.(*jwtlib.SigningMethodHMAC); !ok || t.Method.Alg() != jwtlib.SigningMethodHS256.Alg() {
				return nil, fiber.NewError(fiber.StatusUnauthorized, "unexpected signing method")
			}
			return []byte(secret), nil
		})
		if err != nil || !token.Valid {
			return unauthorized(c, "invalid or expired token")
		}

		// Optional: manual exp check for MapClaims (jwt/v5 requires RegisteredClaims for auto-validations)
		if claims, ok := token.Claims.(jwtlib.MapClaims); ok {
			if expVal, ok2 := claims["exp"]; ok2 {
				switch exp := expVal.(type) {
				case float64:
					if time.Now().Unix() > int64(exp) {
						return unauthorized(c, "token expired")
					}
				case int64:
					if time.Now().Unix() > exp {
						return unauthorized(c, "token expired")
					}
				}
			}
		}

		// store the parsed token for handlers
		c.Locals("user", token)
		return c.Next()
	}
}

func unauthorized(c fiber.Ctx, msg string) error {
	return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
		"status":  "error",
		"message": msg,
	})
}

/* =========================
   Auth helpers
========================= */

func createToken(userID string, secret string) (string, error) {
	claims := jwtlib.MapClaims{
		"sub": userID,
		"exp": time.Now().Add(24 * time.Hour).Unix(),
		"iat": time.Now().Unix(),
		"iss": "go-todo-app",
	}
	token := jwtlib.NewWithClaims(jwtlib.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

/* =========================
   Public Handlers
========================= */

func register(c fiber.Ctx) error {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return jsonErr(c, fiber.StatusBadRequest, "invalid JSON body")
	}
	email := strings.TrimSpace(strings.ToLower(body.Email))
	pass := body.Password
	if email == "" || pass == "" {
		return jsonErr(c, fiber.StatusBadRequest, "`email` and `password` are required")
	}
	if !strings.Contains(email, "@") {
		return jsonErr(c, fiber.StatusBadRequest, "invalid email")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		return jsonErr(c, fiber.StatusInternalServerError, "failed to hash password")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := userCol.InsertOne(ctx, User{
		Email:    email,
		Password: string(hash),
	})
	if err != nil {
		var writeEx mongo.WriteException
		if errors.As(err, &writeEx) && len(writeEx.WriteErrors) > 0 && writeEx.WriteErrors[0].Code == 11000 {
			return jsonErr(c, fiber.StatusConflict, "email already registered")
		}
		return jsonErr(c, fiber.StatusInternalServerError, "failed to register")
	}

	return c.Status(fiber.StatusCreated).JSON(fiber.Map{
		"status": "success",
		"userId": res.InsertedID,
	})
}

func login(secret string) fiber.Handler {
	return func(c fiber.Ctx) error {
		var body struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := c.Bind().Body(&body); err != nil {
			return jsonErr(c, fiber.StatusBadRequest, "invalid JSON body")
		}
		email := strings.TrimSpace(strings.ToLower(body.Email))
		pass := body.Password
		if email == "" || pass == "" {
			return jsonErr(c, fiber.StatusBadRequest, "`email` and `password` are required")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var u User
		if err := userCol.FindOne(ctx, bson.M{"email": email}).Decode(&u); err != nil {
			return jsonErr(c, fiber.StatusUnauthorized, "invalid credentials")
		}
		if err := bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(pass)); err != nil {
			return jsonErr(c, fiber.StatusUnauthorized, "invalid credentials")
		}

		token, err := createToken(u.ID.Hex(), secret)
		if err != nil {
			return jsonErr(c, fiber.StatusInternalServerError, "failed to create token")
		}

		return c.JSON(fiber.Map{
			"status": "success",
			"token":  token,
		})
	}
}

/* =========================
   Protected Handlers
========================= */

func me(c fiber.Ctx) error {
	tok, ok := c.Locals("user").(*jwtlib.Token)
	if !ok || tok == nil {
		return jsonErr(c, fiber.StatusUnauthorized, "unauthorized")
	}
	claims, ok := tok.Claims.(jwtlib.MapClaims)
	if !ok {
		return jsonErr(c, fiber.StatusUnauthorized, "invalid token claims")
	}
	userID, _ := claims["sub"].(string)

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status": "success",
		"userID": userID,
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

	var todos []Todo
	if err := cur.All(ctx, &todos); err != nil {
		return jsonErr(c, fiber.StatusInternalServerError, "failed to decode todos")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status": "success",
		"data":   todos,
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
		Completed *bool  `json:"completed"`
	}
	if err := c.Bind().Body(&body); err != nil {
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

	var raw map[string]interface{}
	if err := c.Bind().Body(&raw); err != nil {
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

/* =========================
   Shared helpers
========================= */

func health(c fiber.Ctx) error {
	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status": "ok",
		"db":     "connected",
	})
}

func jsonErr(c fiber.Ctx, status int, msg string) error {
	return c.Status(status).JSON(fiber.Map{
		"status":  "error",
		"message": msg,
	})
}
