package main

import (
	"fmt"
	"log"
	"os"
)

func main() {
	port := os.Getenv("API_PORT")
	if port == "" {
		port = "8080"
	}

	fmt.Printf("nora API server starting on :%s\n", port)
	log.Fatal(fmt.Errorf("api server not yet implemented"))
}
