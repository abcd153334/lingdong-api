package contractderive

import (
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	specdsl "lingdong-api/internal/relay/spec"
	specsvc "lingdong-api/internal/service/spec"
)

// Collect 读取模型的全部启用绑定事实（渠道停用的绑定不参与推导）。
func Collect(db *gorm.DB, modelID string) ([]BindingFacts, error) {
	var bindings []model.ModelBinding
	if err := db.Where("model_id = ? AND enabled = ?", modelID, true).Find(&bindings).Error; err != nil {
		return nil, err
	}
	if len(bindings) == 0 {
		return nil, nil
	}
	ids := make([]uint64, 0, len(bindings))
	for _, b := range bindings {
		ids = append(ids, b.ChannelID)
	}
	var channels []model.Channel
	if err := db.Where("id IN ? AND status = ?", ids, model.ChannelStatusEnabled).Find(&channels).Error; err != nil {
		return nil, err
	}
	byID := make(map[uint64]model.Channel, len(channels))
	for _, c := range channels {
		byID[c.ID] = c
	}
	out := make([]BindingFacts, 0, len(bindings))
	for _, b := range bindings {
		c, ok := byID[b.ChannelID]
		if !ok {
			continue
		}
		out = append(out, factsOfChannel(model.EffectiveAdapterID(b.AdapterID, c.AdapterID)))
	}
	return out, nil
}

func factsOfChannel(adapterID string) BindingFacts {
	f := BindingFacts{AdapterID: adapterID}
	if adapter, ok := relay.GetAdapter(adapterID); ok {
		f.Caps = adapter.Caps()
	}
	for _, kind := range relay.SyncEndpointKinds {
		key := relay.EndpointPathOf(kind)
		if key == "" {
			continue
		}
		if relay.SupportsEndpointOn(adapterID, kind) {
			f.Endpoints = append(f.Endpoints, apidoc.NormalizeEndpointKey(key))
		}
	}
	for _, key := range relay.AsyncEndpointsOf(adapterID) {
		f.AsyncEndpoints = append(f.AsyncEndpoints, apidoc.NormalizeEndpointKey(key))
	}
	if slug, ok := strings.CutPrefix(adapterID, "spec:"); ok {
		if spec, err := specsvc.ResolveBySlug(slug); err == nil && spec != nil {
			f.RequestFields = specRequestFields(spec)
		}
	}
	return f
}

func specRequestFields(spec *specdsl.Spec) []RequestField {
	byName := map[string]*RequestField{}
	order := make([]string, 0, 8)
	for key, ep := range spec.Endpoints {
		if specdsl.IsPollKey(key) {
			continue
		}
		for _, rf := range ep.RequestFields {
			name := strings.TrimSpace(rf.Name)
			if name == "" {
				continue
			}
			existing, ok := byName[name]
			if !ok {
				byName[name] = &RequestField{
					Name: name, Type: rf.Type, Enum: append([]string(nil), rf.Enum...),
					Required: rf.Required, Default: rf.Default, Desc: rf.Desc,
				}
				order = append(order, name)
				continue
			}
			// 同名跨端点：枚举取交集（两边都声明时），类型以先声明为准。
			if len(existing.Enum) > 0 && len(rf.Enum) > 0 {
				existing.Enum = intersectStrings(existing.Enum, rf.Enum)
			}
		}
	}
	out := make([]RequestField, 0, len(order))
	for _, name := range order {
		out = append(out, *byName[name])
	}
	return out
}

func intersectStrings(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	allow := make(map[string]bool, len(b))
	for _, v := range b {
		allow[v] = true
	}
	out := make([]string, 0, len(a))
	for _, v := range a {
		if allow[v] {
			out = append(out, v)
		}
	}
	return out
}
