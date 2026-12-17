package restApi

import (
	"github.com/gin-gonic/gin"
)

func SendError(c *gin.Context, errorCode int, err error) {
	message := ""
	if err != nil {
		message = err.Error()
	}
	c.JSON(errorCode,
		&APIError{
			ErrorCode:    errorCode,
			ErrorMessage: message,
		})
}
