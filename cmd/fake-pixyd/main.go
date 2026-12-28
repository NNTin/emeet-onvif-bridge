// Command fake-pixyd serves an in-memory stand-in for emeet-pixyd's HTTP
// JSON API, for integration tests and development without a camera.
//
//	fake-pixyd -listen 127.0.0.1:18090 [-spec contracts/provider/emeet-pixyd.openapi.json] [-mode privacy]
package main

import (
	"flag"
	"log"
	"net/http"
	"os"

	"github.com/NNTin/emeet-onvif-bridge/internal/fakepixyd"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18090", "listen address")
	specPath := flag.String("spec", "", "OpenAPI document to serve as /openapi.json")
	mode := flag.String("mode", "idle", "initial camera mode: idle, tracking or privacy")
	flag.Parse()
	var spec []byte
	if *specPath != "" {
		b, err := os.ReadFile(*specPath)
		if err != nil {
			log.Fatal(err)
		}
		spec = b
	}
	d := fakepixyd.New(spec)
	d.SetMode(*mode)
	log.Printf("fake-pixyd listening on %s", *listen)
	log.Fatal(http.ListenAndServe(*listen, d))
}
