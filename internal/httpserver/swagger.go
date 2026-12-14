//go:build swagger

package httpserver

import (
	"github.com/gin-gonic/gin"
	swaggerfiles "github.com/swaggo/files"
	ginswagger "github.com/swaggo/gin-swagger"

	"github.com/yourorg/checkin-api/docs/swagger"
)

// swaggerCompiled reports whether this binary was built with -tags swagger.
const swaggerCompiled = true

// mountSwagger serves Swagger UI at /swagger/index.html and the spec at /swagger/doc.json.
func mountSwagger(r *gin.Engine) {
	swagger.SwaggerInfo.Host = "" // use the host the UI was loaded from
	r.GET("/swagger/*any", ginswagger.WrapHandler(swaggerfiles.Handler, ginswagger.PersistAuthorization(true)))
}
