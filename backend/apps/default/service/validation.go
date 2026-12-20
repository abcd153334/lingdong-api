package service

// ValidationError 是字段级校验错误；controller 直接把它转成 invalid_param 的文案。
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

func invalid(field, msg string) error { return &ValidationError{Field: field, Message: msg} }
