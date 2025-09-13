package main

import (
	"log"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/gofiber/fiber/v3"
	"github.com/joho/godotenv"
)

type Todo struct {
	ID        int    `json:"id"`
	Title     string `json:"title"`
	Completed bool   `json:"completed"` // ✅ new field
}

var (
	todos []Todo
	mu    sync.Mutex
)

func main() {
	app := fiber.New()
	err := godotenv.Load(".env")
	if err != nil {
		log.Fatal("Error loading .env file")
	}

	PORT := os.Getenv("PORT")
	// POST /todo — create
	app.Post("/todo", func(c fiber.Ctx) error {
		var todo Todo

		// Parse JSON body
		if err := c.Bind().JSON(&todo); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"status":  "error",
				"message": "invalid  body",
			})
		}

		if strings.TrimSpace(todo.Title) == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"status":  "error",
				"message": "title is required",
			})
		}

		mu.Lock()
		defer mu.Unlock()

		todo.ID = len(todos) + 1
		// default Completed to false if not set
		todo.Completed = false
		todos = append(todos, todo)

		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"status": "success",
			"data":   todo,
		})
	})
	//  Get single todo
	app.Get("/todo/:id", func(c fiber.Ctx) error {
		idStr := c.Params("id")
		id, err := strconv.Atoi(idStr)
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"status":  "error",
				"message": "invalid ID",
			})
		}

		mu.Lock()
		defer mu.Unlock()

		for _, todo := range todos {
			if todo.ID == id {
				return c.Status(fiber.StatusOK).JSON(fiber.Map{
					"status": "success",
					"data":   todo,
				})
			}
		}

		// only if we didn't find it in the loop
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
			"status":  "error",
			"message": "todo not found",
		})
	})

	// GET /todo — list
	app.Get("/todos", func(c fiber.Ctx) error {
		mu.Lock()
		defer mu.Unlock()

		// Ensure we return [] instead of null if no todos exist
		data := todos
		if data == nil {
			data = []Todo{}
		}

		return c.Status(fiber.StatusOK).JSON(fiber.Map{
			"status": "success",
			"data":   data,
			"total":  len(todos),
		})
	})
	//  Update todo
	app.Patch("/todo/:id", func(c fiber.Ctx) error {
		idStr := c.Params("id")
		id, err := strconv.Atoi(idStr)
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"status":  "error",
				"message": "invalid ID",
			})
		}

		// Parse JSON body into generic map
		var raw map[string]interface{}
		if err := c.Bind().JSON(&raw); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"status":  "error",
				"message": "invalid  body",
			})
		}

		var title *string
		var completed *bool

		// Validate "title" if present
		if val, ok := raw["title"]; ok {
			if s, ok := val.(string); ok {
				title = &s
			} else {
				return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
					"status":  "error",
					"message": "`title` must be a string",
				})
			}
		}

		// Validate "completed" if present
		if val, ok := raw["completed"]; ok {
			if b, ok := val.(bool); ok {
				completed = &b
			} else {
				return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
					"status":  "error",
					"message": "`completed` must be a boolean (true/false)",
				})
			}
		}

		mu.Lock()
		defer mu.Unlock()

		for i := range todos {
			if todos[i].ID == id {
				if title != nil {
					todos[i].Title = *title
				}
				if completed != nil {
					todos[i].Completed = *completed
				}
				return c.Status(fiber.StatusOK).JSON(fiber.Map{
					"status": "success",
					"data":   todos[i],
				})
			}
		}

		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
			"status":  "error",
			"message": "todo not found",
		})
	})

	//    delete todo
	app.Delete("/todo/:id", func(c fiber.Ctx) error {
		idStr := c.Params("id")
		id, err := strconv.Atoi(idStr)
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"status":  "error",
				"message": "invalid ID",
			})
		}

		mu.Lock()
		defer mu.Unlock()

		for i := range todos {
			if todos[i].ID == id {
				todos = append(todos[:i], todos[i+1:]...)
				return c.Status(fiber.StatusOK).JSON(fiber.Map{
					"status":  "success",
					"data":    todos,
					"message": "todo deleted",
				})
			}
		}

		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
			"status":  "error",
			"message": "todo not found",
		})
	})
	log.Fatal(app.Listen(":" + PORT))
}
