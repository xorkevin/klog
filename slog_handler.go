package klog

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"xorkevin.dev/kerrors"
)

var slogBuiltinKeys = map[string]struct{}{
	slog.TimeKey:    {},
	slog.LevelKey:   {},
	slog.SourceKey:  {},
	slog.MessageKey: {},
}

type (
	// SlogHandler writes logs to an [slog.Handler]
	SlogHandler struct {
		fieldMod     string
		modSeparator string
		mod          string
		attrs        []Attr
		attrKeySet   map[string]struct{}
		slogHandler  slog.Handler
		baseHandler  slog.Handler
	}

	// SlogHandlerOpts are options for configuring an slog handler adapter
	SlogHandlerOpts struct {
		FieldMod     string
		ModSeparator string
	}

	// CommonSlogHandlerOpts are options for configuring a common slog handler
	CommonSlogHandlerOpts struct {
		Level           slog.Leveler
		FieldTime       string
		FieldTimeLoc    *time.Location
		FieldTimeFormat string
		FieldSrc        string
		ReplaceAttr     func(groups []string, a slog.Attr) slog.Attr
	}
)

// NewSlogHandler creates a new [*SlogHandler]
func NewSlogHandler(handler slog.Handler, opts *SlogHandlerOpts) *SlogHandler {
	if opts == nil {
		opts = &SlogHandlerOpts{
			FieldMod:     "mod",
			ModSeparator: ".",
		}
	}
	return &SlogHandler{
		fieldMod:     opts.FieldMod,
		modSeparator: opts.ModSeparator,
		mod:          "",
		attrs:        nil,
		attrKeySet:   map[string]struct{}{},
		slogHandler:  handler,
		baseHandler:  handler,
	}
}

func copyCommonHandlerOptsWithDefault(commonOpts *CommonSlogHandlerOpts) *CommonSlogHandlerOpts {
	if commonOpts != nil {
		return &CommonSlogHandlerOpts{
			Level:           commonOpts.Level,
			FieldTime:       commonOpts.FieldTime,
			FieldTimeLoc:    commonOpts.FieldTimeLoc,
			FieldTimeFormat: commonOpts.FieldTimeFormat,
			FieldSrc:        commonOpts.FieldSrc,
			ReplaceAttr:     commonOpts.ReplaceAttr,
		}
	}
	return &CommonSlogHandlerOpts{
		Level:           LevelInfo,
		FieldTime:       "t",
		FieldTimeLoc:    nil,
		FieldTimeFormat: time.RFC3339Nano,
		FieldSrc:        "src",
		ReplaceAttr:     nil,
	}
}

func (c *CommonSlogHandlerOpts) replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		switch a.Key {
		case slog.TimeKey:
			{
				if c.FieldTime == "" {
					return Attr{}
				}
				return AString(c.FieldTime, a.Value.Time().In(c.FieldTimeLoc).Format(c.FieldTimeFormat))
			}
		case slog.SourceKey:
			{
				if c.FieldSrc == "" {
					return Attr{}
				}
				src, ok := a.Value.Any().(*slog.Source)
				if !ok || src == nil || (*src == slog.Source{}) {
					return a
				}
				return AGroup(
					c.FieldSrc,
					AString("fn", src.Function),
					AString("file", src.File+":"+strconv.Itoa(src.Line)),
				)
			}
		}
	}
	if c.ReplaceAttr != nil {
		return c.ReplaceAttr(groups, a)
	}
	return a
}

func (c *CommonSlogHandlerOpts) toSlogHandlerOptions() *slog.HandlerOptions {
	if c.FieldTimeLoc == nil {
		c.FieldTimeLoc = time.UTC
	}
	return &slog.HandlerOptions{
		Level:       c.Level,
		AddSource:   c.FieldSrc != "",
		ReplaceAttr: c.replaceAttr,
	}
}

func NewTextSlogHandler(w io.Writer, commonOpts *CommonSlogHandlerOpts, opts *SlogHandlerOpts) *SlogHandler {
	commonOpts = copyCommonHandlerOptsWithDefault(commonOpts)
	if commonOpts.FieldTimeLoc == nil {
		commonOpts.FieldTimeLoc = time.Local
	}
	return NewSlogHandler(slog.NewTextHandler(w, commonOpts.toSlogHandlerOptions()), opts)
}

func NewJSONSlogHandler(w io.Writer, commonOpts *CommonSlogHandlerOpts, opts *SlogHandlerOpts) *SlogHandler {
	commonOpts = copyCommonHandlerOptsWithDefault(commonOpts)
	return NewSlogHandler(slog.NewJSONHandler(w, commonOpts.toSlogHandlerOptions()), opts)
}

func (h *SlogHandler) clone() *SlogHandler {
	return &SlogHandler{
		fieldMod:     h.fieldMod,
		modSeparator: h.modSeparator,
		mod:          h.mod,
		attrs:        slices.Clone(h.attrs),
		attrKeySet:   maps.Clone(h.attrKeySet),
		slogHandler:  h.slogHandler,
		baseHandler:  h.baseHandler,
	}
}

func (h *SlogHandler) checkAttrKey(k string) bool {
	if k == "" {
		return true
	}
	if k == h.fieldMod {
		return true
	}
	if _, ok := slogBuiltinKeys[k]; ok {
		return true
	}
	if _, ok := h.attrKeySet[k]; ok {
		return true
	}
	return false
}

func (h *SlogHandler) Enabled(ctx context.Context, level Level) bool {
	return h.slogHandler.Enabled(ctx, level)
}

func (h *SlogHandler) Handle(ctx context.Context, r Record) error {
	r2 := NewRecord(r.Time, r.Level, r.Message, r.PC)
	attrKeys := map[string]struct{}{}
	addFilteredAttrs := func(attr Attr) bool {
		if h.checkAttrKey(attr.Key) {
			return true
		}
		if _, ok := attrKeys[attr.Key]; ok {
			return true
		}
		attrKeys[attr.Key] = struct{}{}
		if attr.Value.Kind() == slog.KindAny {
			if verr, ok := attr.Value.Any().(error); ok {
				attr = AAny(attr.Key, errLogValuer{err: verr})
			}
		}
		r2.AddAttrs(attr)
		return true
	}
	// ctx attrs have precedence of child before parent adhering to
	// [context.Context] Value semantics
	for ctxAttrs := getCtxAttrs(ctx); ctxAttrs != nil; ctxAttrs = ctxAttrs.parent {
		ctxAttrs.attrs.readAttrs(addFilteredAttrs)
	}
	// attrs on the record have lowest precedence as to avoid overriding attrs on
	// the context and handler
	r.Attrs(addFilteredAttrs)
	return h.slogHandler.Handle(ctx, r2)
}

type (
	errLogValuer struct {
		err error
	}
)

func (e errLogValuer) LogValue() slog.Value {
	return slog.AnyValue(kerrors.JSONValue(e.err))
}

func (h *SlogHandler) Subhandler(modSegment string, attrs []Attr) Handler {
	h2 := h.clone()
	addMod := false
	if modSegment != "" {
		h2.mod += h2.modSeparator + modSegment
		if h2.fieldMod != "" {
			addMod = true
		}
	}
	addAttrs := false
	if len(attrs) > 0 {
		for _, i := range attrs {
			if h2.checkAttrKey(i.Key) {
				continue
			}
			h2.attrKeySet[i.Key] = struct{}{}
			h2.attrs = append(h2.attrs, i)
			addAttrs = true
		}
	}
	if addMod || addAttrs {
		h2.slogHandler = h2.baseHandler
		if h2.fieldMod != "" && h2.mod != "" {
			h2.slogHandler = h2.slogHandler.WithAttrs([]Attr{AString(h2.fieldMod, h2.mod)})
		}
		if len(h2.attrs) > 0 {
			h2.slogHandler = h2.slogHandler.WithAttrs(h2.attrs)
		}
	}
	return h2
}
