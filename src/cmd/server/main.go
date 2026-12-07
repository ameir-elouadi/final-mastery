package main

import (
	"cmp"
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"album-store/internal/albumstore"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	// The SDK keeps only 10 idle connections per host by default. Under load
	// that forces a new TLS handshake on many requests and inflates p95.
	httpClient := awshttp.NewBuildableClient().WithTransportOptions(func(t *http.Transport) {
		t.MaxIdleConns = 0 // no overall limit
		t.MaxIdleConnsPerHost = 512
	})
	cfg, err := config.LoadDefaultConfig(ctx, config.WithHTTPClient(httpClient))
	if err != nil {
		log.Fatal(err)
	}

	store := &albumstore.DynamoStore{
		Client:        dynamodb.NewFromConfig(cfg),
		AlbumsTable:   mustEnv("ALBUMS_TABLE"),
		PhotosTable:   mustEnv("PHOTOS_TABLE"),
		CountersTable: mustEnv("COUNTERS_TABLE"),
	}
	blobs := albumstore.NewS3Blobs(s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = os.Getenv("S3_PATH_STYLE") == "true" // local S3 stand-ins only
	}), mustEnv("PHOTOS_BUCKET"))
	app := albumstore.NewServer(store, blobs)

	srv := &http.Server{
		Addr:    ":" + cmp.Or(os.Getenv("PORT"), "8080"),
		Handler: app.Handler(),
		// No ReadTimeout: a 200 MB upload may legitimately take minutes.
		ReadHeaderTimeout: 10 * time.Second,
		// Must exceed the ALB idle timeout, or the ALB reuses closed connections and returns 502.
		IdleTimeout: 10 * time.Minute,
	}
	go func() {
		log.Printf("listening on %s", srv.Addr)
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	log.Print("shutting down: finishing accepted uploads")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	app.Wait() // ECS kills the task at stopTimeout if this takes too long
}

func mustEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("%s is required", name)
	}
	return v
}
