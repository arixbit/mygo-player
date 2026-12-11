//go:build ios

package player

import (
	"github.com/egoist/mygo/native"
	"github.com/egoist/mygo/ui"
)

// MyGo's Frame returns an internal scene image. Inferring that type from
// tex.Frame preserves its GPU image and the ImageSource sampling contract.
type sampledTexture[T any] struct {
	*native.Texture
	renderer *iosRenderer
	frame    func(any, func()) T
}

func newSampledTexture[T any](renderer *iosRenderer, tex *native.Texture, frame func(any, func()) T) ui.ImageSource {
	return &sampledTexture[T]{Texture: tex, renderer: renderer, frame: frame}
}

func (s *sampledTexture[T]) Frame(key any, invalidate func()) T {
	s.renderer.deliveryMu.Lock()
	defer s.renderer.deliveryMu.Unlock()
	img := s.frame(key, invalidate)
	s.renderer.didSampleSurface()
	return img
}
