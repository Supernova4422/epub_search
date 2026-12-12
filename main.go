package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

// resolveSubfolder validates that subfolder is a single directory name inside baseDir
// and prevents path traversal (e.g. "../", absolute paths, or nested separators).
func resolveSubfolder(baseDir, subfolder string) (string, error) {
	if subfolder == "" {
		return "", errors.New("missing folder parameter")
	}
	if strings.ContainsAny(subfolder, `/\`) || subfolder == "." || subfolder == ".." || filepath.Base(subfolder) != subfolder {
		return "", errors.New("invalid folder parameter")
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(filepath.Join(absBase, subfolder))
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("folder escapes base directory")
	}
	return absTarget, nil
}

func searchFile(ctx context.Context, tracer trace.Tracer, fullPath, fileName, query string) (int, []string, bool, error) {
	_, fileSpan := tracer.Start(ctx, "search"+fileName)
	defer fileSpan.End()

	contents, err := os.Open(fullPath)
	if err != nil {
		return 0, nil, false, err
	}
	defer contents.Close()

	rank, result, err := GetAdjacent(query, contents)
	if err != nil {
		return 0, nil, false, nil
	}

	outputs := make([]string, 0, len(result.Nodes))
	for i := 0; i < len(result.Nodes); i++ {
		node := result.Eq(i)
		parent := node.Parent()
		output := parent.Text()
		output = strings.ReplaceAll(output, "\n", " ")
		outputs = append(outputs, output)
	}
	return rank, outputs, true, nil
}

func newSearchHandler(folder string, tracer trace.Tracer, opsProcessed prometheus.Counter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if opsProcessed != nil {
			opsProcessed.Inc()
		}

		reqCtx, span := tracer.Start(r.Context(), "request")
		defer span.End()

		subfolder := r.URL.Query().Get("f")
		query := r.URL.Query().Get("q")

		log.Println("Received request with query:", query)

		queryFolder, err := resolveSubfolder(folder, subfolder)
		if err != nil {
			http.Error(w, "invalid folder", http.StatusBadRequest)
			return
		}

		files, err := os.ReadDir(queryFolder)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				http.Error(w, "folder not found", http.StatusNotFound)
			} else {
				http.Error(w, "failed to read folder", http.StatusInternalServerError)
			}
			return
		}

		bestRank := -1
		matches := make([]string, 0)

		for _, file := range files {
			if file.IsDir() {
				continue
			}

			fullPath := filepath.Join(queryFolder, file.Name())
			rank, outputs, found, err := searchFile(reqCtx, tracer, fullPath, file.Name(), query)
			if err != nil {
				log.Println("Error opening file:", err)
				http.Error(w, "failed to read source file", http.StatusInternalServerError)
				return
			}
			if !found {
				continue
			}

			if bestRank < 0 {
				bestRank = rank
			}

			for _, output := range outputs {
				if rank < bestRank {
					matches = append(matches, "")
					copy(matches[1:], matches)
					matches[0] = output
				} else {
					matches = append(matches, output)
				}
			}
		}

		result := ""
		for _, match := range matches {
			joined := result
			if joined != "" {
				joined += "\n"
			}

			joined += match
			if len(joined) > 1500 {
				break
			}
			result = joined
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<p id=\"result\">%s</p>", html.EscapeString(result))
	}
}

func main() {
	log.Println("Starting")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// Set up OpenTelemetry.
	otelShutdown, err := setupOTelSDK(ctx)
	if err != nil {
		return
	}

	// Handle shutdown properly so nothing leaks.
	defer func() {
		err = errors.Join(err, otelShutdown(context.Background()))
	}()

	var port int
	var folder string

	// flags declaration using flag package
	flag.IntVar(&port, "p", 0, "Port this server will run on.")
	flag.StringVar(
		&folder,
		"f",
		"",
		"Path to folder that contains folders that contain source files.",
	)

	flag.Parse()

	log.Println("Using Port:", port, "with folder:", folder)

	opsProcessed := promauto.NewCounter(prometheus.CounterOpts{
		Name: "epubSearch_Query",
		Help: "The total number of processed queries",
	})

	tracer := otel.Tracer("epub_search")
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	mux.HandleFunc("/", newSearchHandler(folder, tracer, opsProcessed))

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	log.Fatal(server.ListenAndServe())
}
