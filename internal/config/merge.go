package config

import "reflect"

// Merge keeps local edits and edits already stored on disk.
// base is the config this process last loaded or saved, next is base plus this
// process's edits, and disk is the file as another process may have saved it.
// A field this process did not change keeps the disk value. Slices of accounts,
// API keys, model overrides, routing rules, and privacy patterns merge by id,
// so an add in one process survives an edit in the other.
func Merge(base, next, disk *Config) *Config {
	if next == nil {
		return Clone(disk)
	}
	if disk == nil || base == nil {
		return Clone(next)
	}
	out := Clone(disk)
	mergeStruct(reflect.ValueOf(base).Elem(), reflect.ValueOf(next).Elem(), reflect.ValueOf(out).Elem())
	return out
}

// Clone returns a deep copy. The result shares no maps or slices with cfg.
func Clone(cfg *Config) *Config {
	if cfg == nil {
		return nil
	}
	out := new(Config)
	reflect.ValueOf(out).Elem().Set(deepClone(reflect.ValueOf(cfg).Elem()))
	return out
}

func deepClone(src reflect.Value) reflect.Value {
	if !src.IsValid() {
		return src
	}
	switch src.Kind() {
	case reflect.Pointer:
		if src.IsNil() {
			return reflect.Zero(src.Type())
		}
		cp := reflect.New(src.Type().Elem())
		cp.Elem().Set(deepClone(src.Elem()))
		return cp
	case reflect.Slice:
		if src.IsNil() {
			return reflect.Zero(src.Type())
		}
		cp := reflect.MakeSlice(src.Type(), src.Len(), src.Len())
		for i := 0; i < src.Len(); i++ {
			cp.Index(i).Set(deepClone(src.Index(i)))
		}
		return cp
	case reflect.Map:
		if src.IsNil() {
			return reflect.Zero(src.Type())
		}
		cp := reflect.MakeMapWithSize(src.Type(), src.Len())
		for _, k := range src.MapKeys() {
			cp.SetMapIndex(deepClone(k), deepClone(src.MapIndex(k)))
		}
		return cp
	case reflect.Struct:
		cp := reflect.New(src.Type()).Elem()
		for i := 0; i < src.NumField(); i++ {
			if cp.Field(i).CanSet() {
				cp.Field(i).Set(deepClone(src.Field(i)))
			}
		}
		return cp
	default:
		cp := reflect.New(src.Type()).Elem()
		if cp.CanSet() {
			cp.Set(src)
		}
		return cp
	}
}

func mergeStruct(base, next, dst reflect.Value) {
	for i := 0; i < next.NumField(); i++ {
		if next.Type().Field(i).PkgPath != "" {
			continue
		}
		mergeField(base.Field(i), next.Field(i), dst.Field(i))
	}
}

func mergeField(base, next, dst reflect.Value) {
	if base.IsValid() && valuesEqual(base, next) {
		return
	}
	switch next.Kind() {
	case reflect.Pointer:
		mergePointer(base, next, dst)
	case reflect.Struct:
		if base.IsValid() && base.Kind() == reflect.Struct && dst.Kind() == reflect.Struct {
			mergeStruct(base, next, dst)
			return
		}
		dst.Set(deepClone(next))
	case reflect.Map:
		mergeMap(base, next, dst)
	case reflect.Slice:
		if idSlice(next) && (base.Kind() != reflect.Slice || idSlice(base)) && idSlice(dst) {
			mergeIDSlice(base, next, dst)
			return
		}
		dst.Set(deepClone(next))
	default:
		dst.Set(deepClone(next))
	}
}

func mergePointer(base, next, dst reflect.Value) {
	if next.IsNil() {
		dst.Set(reflect.Zero(dst.Type()))
		return
	}
	if dst.IsNil() {
		dst.Set(deepClone(next))
		return
	}
	b := reflect.Value{}
	if base.IsValid() && !base.IsNil() && base.Elem().Kind() == reflect.Struct {
		b = base.Elem()
	} else {
		b = reflect.Zero(next.Elem().Type())
	}
	if next.Elem().Kind() == reflect.Struct && dst.Elem().Kind() == reflect.Struct {
		mergeStruct(b, next.Elem(), dst.Elem())
		return
	}
	dst.Set(deepClone(next))
}

func mergeMap(base, next, dst reflect.Value) {
	if next.IsNil() {
		dst.Set(reflect.Zero(dst.Type()))
		return
	}
	if dst.IsNil() {
		dst.Set(reflect.MakeMapWithSize(dst.Type(), next.Len()))
	}
	nextKeys := map[string]reflect.Value{}
	for _, k := range next.MapKeys() {
		nextKeys[mapKey(k)] = k
		nv := next.MapIndex(k)
		bv := reflect.Value{}
		if base.IsValid() && !base.IsNil() {
			bv = base.MapIndex(k)
		}
		if bv.IsValid() && valuesEqual(bv, nv) {
			continue
		}
		dv := dst.MapIndex(k)
		if !dv.IsValid() {
			dst.SetMapIndex(k, deepClone(nv))
			continue
		}
		merged := deepClone(dv)
		// Map values are not addressable. Merge into a fresh copy, then store it.
		holder := reflect.New(merged.Type()).Elem()
		holder.Set(merged)
		mergeField(bv, nv, holder)
		dst.SetMapIndex(k, holder)
	}
	if !base.IsValid() || base.IsNil() {
		return
	}
	for _, k := range base.MapKeys() {
		if _, ok := nextKeys[mapKey(k)]; !ok {
			dst.SetMapIndex(k, reflect.Value{})
		}
	}
}

func mapKey(k reflect.Value) string {
	return k.String()
}

func idSlice(v reflect.Value) bool {
	if v.Kind() != reflect.Slice || v.Type().Elem().Kind() != reflect.Struct {
		return false
	}
	switch v.Type().Elem().Name() {
	case "AccountConfig", "ClientKey", "ModelOverride", "RoutingRule", "PrivacyPattern":
		return true
	default:
		return false
	}
}

func mergeIDSlice(base, next, dst reflect.Value) {
	if !keyedOK(base) || !keyedOK(next) || !keyedOK(dst) {
		if !base.IsValid() || !valuesEqual(base, next) {
			dst.Set(deepClone(next))
		}
		return
	}
	baseBy := indexSlice(base)
	diskBy := indexSlice(dst)
	out := reflect.MakeSlice(next.Type(), 0, next.Len()+dst.Len())
	seen := map[string]bool{}
	for i := 0; i < next.Len(); i++ {
		n := next.Index(i)
		key, _ := sliceKey(n)
		seen[key] = true
		b, inBase := baseBy[key]
		d, inDisk := diskBy[key]
		if !inBase {
			if inDisk {
				item := deepClone(d)
				holder := reflect.New(item.Type()).Elem()
				holder.Set(item)
				mergeField(reflect.Value{}, n, holder)
				out = reflect.Append(out, holder)
			} else {
				out = reflect.Append(out, deepClone(n))
			}
			continue
		}
		if !inDisk {
			if valuesEqual(b, n) {
				continue
			}
			out = reflect.Append(out, deepClone(n))
			continue
		}
		item := deepClone(d)
		holder := reflect.New(item.Type()).Elem()
		holder.Set(item)
		mergeField(b, n, holder)
		out = reflect.Append(out, holder)
	}
	for i := 0; i < dst.Len(); i++ {
		d := dst.Index(i)
		key, _ := sliceKey(d)
		if seen[key] {
			continue
		}
		if _, inBase := baseBy[key]; inBase {
			continue
		}
		out = reflect.Append(out, deepClone(d))
	}
	dst.Set(out)
}

func keyedOK(v reflect.Value) bool {
	if !v.IsValid() || v.Kind() != reflect.Slice {
		return true
	}
	seen := map[string]bool{}
	for i := 0; i < v.Len(); i++ {
		key, ok := sliceKey(v.Index(i))
		if !ok || seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

func indexSlice(v reflect.Value) map[string]reflect.Value {
	out := map[string]reflect.Value{}
	if !v.IsValid() {
		return out
	}
	for i := 0; i < v.Len(); i++ {
		item := v.Index(i)
		key, ok := sliceKey(item)
		if ok {
			out[key] = item
		}
	}
	return out
}

func sliceKey(v reflect.Value) (string, bool) {
	switch v.Type().Name() {
	case "AccountConfig":
		id := v.FieldByName("ID").String()
		if id == "" {
			id = v.FieldByName("Backend").String() + "/" + v.FieldByName("Name").String()
		}
		return "acct:" + id, id != "" && id != "/"
	case "ClientKey":
		id := v.FieldByName("ID").String()
		if id == "" {
			id = v.FieldByName("Name").String()
		}
		return "key:" + id, id != ""
	case "ModelOverride":
		id := v.FieldByName("ID").String()
		return "model:" + id, id != ""
	case "RoutingRule":
		return "route:" + v.FieldByName("Pattern").String() + "\x00" + v.FieldByName("Project").String(), true
	case "PrivacyPattern":
		name := v.FieldByName("Name").String()
		return "priv:" + name, name != ""
	default:
		return "", false
	}
}

func valuesEqual(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}
