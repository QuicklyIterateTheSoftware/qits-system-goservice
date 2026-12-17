package docs

import _ "embed"

// OpenAPI is the committed OpenAPI 3 document served at /system/q/openapi.
//
//go:embed openapi.yml
var OpenAPI []byte
