// Package httpx contiene los helpers compartidos de request/response JSON y
// el tipo de error de API que usan todos los handlers.
//
// Vive aparte de internal/httpserver para evitar un ciclo de imports:
// httpserver importa los paquetes de dominio (users, friendships, ...) y esos
// paquetes necesitan estos helpers.
package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
)

const maxBodyBytes = 1 << 20 // 1 MiB

// Error es un error de dominio que sabe a que status HTTP corresponde.
type Error struct {
	Status  int
	Code    string
	Message string
	// Fields lleva errores de validacion por campo, si aplica.
	Fields map[string]string
	// wrapped conserva la causa para el log del servidor; nunca se serializa.
	wrapped error
}

func (e *Error) Error() string {
	if e.wrapped != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.wrapped)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.wrapped }

func NewError(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// Wrap adjunta la causa original, que se registra en el log pero no se
// devuelve al cliente.
func (e *Error) Wrap(err error) *Error {
	clone := *e
	clone.wrapped = err
	return &clone
}

var (
	ErrUnauthorized = NewError(http.StatusUnauthorized, "unauthorized", "credenciales invalidas o ausentes")
	ErrForbidden    = NewError(http.StatusForbidden, "forbidden", "no autorizado para esta accion")
	ErrNotFound     = NewError(http.StatusNotFound, "not_found", "recurso no encontrado")
	ErrInternal     = NewError(http.StatusInternalServerError, "internal_error", "error interno del servidor")
)

func BadRequest(message string) *Error {
	return NewError(http.StatusBadRequest, "bad_request", message)
}

func Conflict(message string) *Error {
	return NewError(http.StatusConflict, "conflict", message)
}

// errorBody es la forma estable del error que ve el cliente.
type errorBody struct {
	Error struct {
		Code    string            `json:"code"`
		Message string            `json:"message"`
		Fields  map[string]string `json:"fields,omitempty"`
	} `json:"error"`
}

// JSON escribe una respuesta JSON con el status dado.
func JSON(w http.ResponseWriter, r *http.Request, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if payload == nil || status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	buf, err := json.Marshal(payload)
	if err != nil {
		slog.ErrorContext(r.Context(), "no se pudo serializar la respuesta", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	if _, err := w.Write(buf); err != nil {
		slog.WarnContext(r.Context(), "no se pudo escribir la respuesta", "error", err)
	}
}

// Fail traduce cualquier error a una respuesta JSON. Los errores que no son
// *Error se reportan como 500 y se registran con su causa completa.
func Fail(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		apiErr = ErrInternal.Wrap(err)
	}

	if apiErr.Status >= http.StatusInternalServerError {
		slog.ErrorContext(r.Context(), "request fallido",
			"error", apiErr.Error(), "method", r.Method, "path", r.URL.Path)
	} else {
		slog.DebugContext(r.Context(), "request rechazado",
			"code", apiErr.Code, "status", apiErr.Status,
			"method", r.Method, "path", r.URL.Path, "detail", apiErr.Error())
	}

	var body errorBody
	body.Error.Code = apiErr.Code
	body.Error.Message = apiErr.Message
	body.Error.Fields = apiErr.Fields
	JSON(w, r, apiErr.Status, body)
}

var validate = newValidator()

func newValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	// Sin esto los errores nombran el campo del struct (AvatarURL) en vez del
	// nombre que el cliente mando (avatar_url).
	v.RegisterTagNameFunc(func(field reflect.StructField) string {
		name := strings.SplitN(field.Tag.Get("json"), ",", 2)[0]
		if name == "" || name == "-" {
			return field.Name
		}
		return name
	})
	return v
}

// DecodeAndValidate lee el body JSON en dst y corre las tags `validate`.
// Rechaza campos desconocidos para que un typo del cliente no pase inadvertido.
func DecodeAndValidate(r *http.Request, dst any) error {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		if mediaType := strings.TrimSpace(strings.Split(ct, ";")[0]); mediaType != "application/json" {
			return NewError(http.StatusUnsupportedMediaType, "unsupported_media_type",
				"el content-type debe ser application/json")
		}
	}

	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return BadRequest("el body no es JSON valido o tiene campos desconocidos").Wrap(err)
	}

	if err := validate.Struct(dst); err != nil {
		var invalid *validator.InvalidValidationError
		if errors.As(err, &invalid) {
			return ErrInternal.Wrap(err)
		}
		var verrs validator.ValidationErrors
		if errors.As(err, &verrs) {
			apiErr := NewError(http.StatusUnprocessableEntity, "validation_failed",
				"uno o mas campos son invalidos")
			apiErr.Fields = make(map[string]string, len(verrs))
			for _, fe := range verrs {
				apiErr.Fields[fe.Field()] = describeValidation(fe)
			}
			return apiErr
		}
		return ErrInternal.Wrap(err)
	}
	return nil
}

func describeValidation(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "es obligatorio"
	case "email":
		return "debe ser un email valido"
	case "min":
		return fmt.Sprintf("debe tener al menos %s caracteres", fe.Param())
	case "max":
		return fmt.Sprintf("debe tener como maximo %s caracteres", fe.Param())
	case "oneof":
		return fmt.Sprintf("debe ser uno de: %s", strings.ReplaceAll(fe.Param(), " ", ", "))
	case "alphanum":
		return "solo admite letras y numeros"
	case "url":
		return "debe ser una URL valida"
	case "uuid", "uuid4":
		return "debe ser un UUID valido"
	default:
		return fmt.Sprintf("no cumple la regla %q", fe.Tag())
	}
}

// UUIDParam parsea un UUID desde un valor de path o query.
func UUIDParam(raw, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil {
		return uuid.Nil, BadRequest(fmt.Sprintf("%s debe ser un UUID valido", name)).Wrap(err)
	}
	return id, nil
}
