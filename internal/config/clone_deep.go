package config

import "reflect"

// deepCopyValue returns an independent copy of v: pointers, slices and maps (at any depth) get
// their own allocation, structs are copied field by field. Unexported struct fields are
// carried by the plain struct copy (they cannot be reached through reflection).
//
// Config.Clone uses it for every exported section, so a writer that mutates a clone — the
// write transaction (Core.Update) hands its mutation one — can never be observed through the
// generation an in-flight reader holds, whichever section it touches.
func deepCopyValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(deepCopyValue(v.Elem()))
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(deepCopyValue(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), deepCopyValue(iter.Value()))
		}
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := range v.NumField() {
			if v.Type().Field(i).PkgPath != "" {
				continue
			}
			out.Field(i).Set(deepCopyValue(v.Field(i)))
		}
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(deepCopyValue(v.Elem()))
		return out
	}
	return v
}

// deepCopyExported replaces every exported field of dst (a struct value that currently
// shares memory with src) by a deep copy of the same field of src.
func deepCopyExported(dst, src reflect.Value) {
	t := src.Type()
	for i := range src.NumField() {
		if t.Field(i).PkgPath != "" {
			continue
		}
		dst.Field(i).Set(deepCopyValue(src.Field(i)))
	}
}
