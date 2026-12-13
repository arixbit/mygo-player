package player

import "errors"

// applySubtitleFontLocked installs the validated font as libass's fallback.
// Changing sub-fonts-dir makes mpv rebuild its subtitle renderer, including
// Matroska attachments, without seeking or changing either subtitle track.
// The caller holds cmdMu and supplies a directory containing the font.
func (p *Player) applySubtitleFontLocked(dir, family string) error {
	if dir == "" || family == "" {
		return errors.New("player: missing subtitle font directory or family")
	}
	oldFamily, err := p.client.GetPropertyString("sub-font")
	if err != nil {
		return err
	}
	// mpv reads the default ASS family when it rebuilds libass in response to
	// the directory change. Setting the family afterwards leaves an active
	// track using its previous default until the next rebuild.
	if err := p.client.SetPropertyString("sub-font", family); err != nil {
		return err
	}
	if err := p.client.SetPropertyString("sub-fonts-dir", dir); err != nil {
		return errors.Join(err, p.client.SetPropertyString("sub-font", oldFamily))
	}
	p.markVisualDirty()
	p.ssCache = screenshotCache{}
	if p.renderer != nil {
		p.renderer.RequestRedraw()
	}
	return nil
}
