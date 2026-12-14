//go:build !swagger

package httpserver

import "github.com/gin-gonic/gin"

// Built without -tags swagger (production builds): the spec, Swagger UI assets and
// their dependencies are not compiled into the binary.
const swaggerCompiled = false

func mountSwagger(*gin.Engine) {}
