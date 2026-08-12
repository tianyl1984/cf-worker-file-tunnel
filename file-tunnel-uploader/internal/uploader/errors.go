package uploader

import (
	"errors"

	awshttp "github.com/aws/smithy-go/transport/http"
)

// asResponseError 是 errors.As 的具名封装，避免在调用处引入泛型断言噪音。
func asResponseError(err error, target **awshttp.ResponseError) bool {
	return errors.As(err, target)
}
