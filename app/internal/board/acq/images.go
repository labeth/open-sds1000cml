// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// ImageSwitcher reconfigures the acquisition FPGA between its images: the
// general image and the stacking, protocol, qualifier, stream and fast
// images. All share the SRAM capture ABI.
// TRLC-LINKS: REQ-SDS-141, REQ-SDS-005
type ImageSwitcher interface {
	LoadStack() error
	LoadGeneral() error
	// LoadPacket and LoadLine load the protocol images of
	// ADR-IMAGE-REGROUP-DECIMATION.
	LoadPacket() error
	LoadLine() error
	HasStack() bool
	HasPacket() bool
	HasLine() bool
	// LoadFrame loads the MIL-1553 and SENT image (ADR-TRIGGER-ANY-TIMEBASE).
	LoadFrame() error
	HasFrame() bool
	// LoadStream loads the continuous-capture image roll mode runs on
	// (ADR-STREAM-IMAGE).
	LoadStream() error
	HasStream() bool
	// LoadQualify loads the image with the pulse, slope and video triggers
	// (ADR-HARDWARE-QUALIFIERS).
	LoadQualify() error
	HasQualify() bool
	// LoadFast loads the image with SPI on the samples (ADR-SAMPLE-DOMAIN-SPI).
	LoadFast() error
	HasFast() bool
}

// BitsImages is an ImageSwitcher with the digital stream image
// (ADR-STREAM-BITS).
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035
type BitsImages interface {
	LoadBits() error
	HasBits() bool
}

// The general and stacking images' names beside the protocol images'
// (ImagePacket, ImageQualify, ...): "" is the general image.
const (
	ImageGeneral = ""
	ImageStack   = "stack"
)

// imageFeatures is each image's feature, as Images names it.
var imageFeatures = []struct{ image, feature string }{
	{ImageGeneral, "general"},
	{ImageQualify, "qualify"},
	{ImageFast, "fast-spi"},
	{ImagePacket, "packet-trigger"},
	{ImageLine, "line-trigger"},
	{ImageFrame, "frame-trigger"},
	{ImageStack, "stack"},
	{ImageStream, "stream"},
	{ImageBits, "bits-stream"},
}

// imageNone is no image: a load failed, so what the fabric holds is unknown.
// No trigger finds its image there, and the next choice loads one.
const imageNone = "none"

// errNoLoader is a load without an image loader attached.
var errNoLoader = errors.New("no image switcher")

// imageReload is what a switch stalls acquisition for: the configuration
// over CS3 and the converters' restart.
const imageReload = 1300 * time.Millisecond

// TRLC-LINKS: REQ-SDS-005
func imageName(image string) string {
	if image == ImageGeneral {
		return ImageGeneralName
	}
	return image
}

// imageCalled is image as a trigger waiting for its load says it
// ("loading the qualifier FPGA image"), as the engine's status says it.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-011
func imageCalled(image string) string {
	switch image {
	case ImageQualify:
		return "qualifier"
	case ImageBits:
		return "digital stream"
	}
	return imageName(image)
}

// FeatureOf is image's feature name; "" for an unknown image.
// TRLC-LINKS: REQ-SDS-005
func FeatureOf(image string) string {
	for _, f := range imageFeatures {
		if f.image == image {
			return f.feature
		}
	}
	return ""
}

// SetImages attaches the image loader.
// TRLC-LINKS: REQ-SDS-005
func (b *Board) SetImages(s ImageSwitcher) { b.images = s }

// ImageLoader is the loader the board holds, nil without one.
// TRLC-LINKS: REQ-SDS-005
func (b *Board) ImageLoader() ImageSwitcher { return b.images }

// HasImage reports whether image is built in (the general image always
// is). ANY.
// TRLC-LINKS: REQ-SDS-005
func (b *Board) HasImage(image string) bool {
	if b.images == nil {
		return image == ImageGeneral
	}
	switch image {
	case ImageGeneral:
		return true
	case ImageStack:
		return b.images.HasStack()
	case ImagePacket:
		return b.images.HasPacket()
	case ImageLine:
		return b.images.HasLine()
	case ImageFrame:
		return b.images.HasFrame()
	case ImageStream:
		return b.images.HasStream()
	case ImageBits:
		bi, ok := b.images.(BitsImages)
		return ok && bi.HasBits()
	case ImageQualify:
		return b.images.HasQualify()
	case ImageFast:
		return b.images.HasFast()
	}
	return false
}

// loader is image's load.
// TRLC-LINKS: REQ-SDS-005
func (b *Board) loader(image string) func() error {
	switch image {
	case ImageStack:
		return b.images.LoadStack
	case ImagePacket:
		return b.images.LoadPacket
	case ImageLine:
		return b.images.LoadLine
	case ImageFrame:
		return b.images.LoadFrame
	case ImageStream:
		return b.images.LoadStream
	case ImageBits:
		if bi, ok := b.images.(BitsImages); ok {
			return bi.LoadBits
		}
	case ImageQualify:
		return b.images.LoadQualify
	case ImageFast:
		return b.images.LoadFast
	}
	return b.images.LoadGeneral
}

// LoadImage loads image (the general one for ""). The fabric's record is
// gone afterwards. LONG.
// TRLC-LINKS: REQ-SDS-005
func (b *Board) LoadImage(image string) error {
	if b.images == nil {
		return errNoLoader
	}
	if image == imageNone {
		image = ImageGeneral
	}
	b.imageWanted = image
	// Nobody else is on the bus while the fabric is configured and until it
	// answers (Configure): the panel's poll wrote its registers as the image
	// came up, and the one stream epoch ever seen wrong (0xfffff6ee) followed
	// such a load. An image that does not answer is loaded once more.
	var err error
	if load := b.loader(image); b.mem == nil {
		err = load()
	} else {
		fresh := func() error {
			defer b.scanSettles()
			return load()
		}
		if err = b.mem.Configure(fresh); errors.Is(err, sramcapture.ErrNoAnswer) {
			b.logf("engine: %v - loading it once more", err)
			err = b.mem.Configure(fresh)
		}
	}
	b.state, b.stopped = hal.Idle, true // the fabric applies nothing staged before: the next Arm commits
	b.reloads++
	if b.imageLoaded = image; err != nil {
		b.imageLoaded = imageNone
	}
	b.publishImage()
	return err
}

// imageInUse is the loaded image and what it can do, as the owner published it for
// everybody else.
type imageInUse struct {
	name string
	caps Caps
}

// publishImage shows the others the image in use as it is now. OWNER, after a change
// of either part.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-005
func (b *Board) publishImage() { b.inUse.Store(&imageInUse{b.imageLoaded, b.trig.caps}) }

// imageNow is the image in use. ANY.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-005
func (b *Board) imageNow() imageInUse {
	if p := b.inUse.Load(); p != nil {
		return *p
	}
	return imageInUse{}
}

type imagesFacet Board

// Provides is every image built in.
// TRLC-LINKS: REQ-SDS-005
func (i *imagesFacet) Provides() []hal.ImageSet {
	b := (*Board)(i)
	var out []hal.ImageSet
	for _, f := range imageFeatures {
		if b.HasImage(f.image) {
			out = append(out, hal.ImageSet{Name: imageName(f.image), Called: imageCalled(f.image), Features: []string{f.feature}, Triggers: b.imageTrigCaps(f.image), Needs: []string{"sram"}, ReloadCost: imageReload})
		}
	}
	return out
}

// Current is the image in use; one without features after a load that failed.
// TRLC-LINKS: REQ-SDS-005
func (i *imagesFacet) Current() hal.ImageSet {
	b := (*Board)(i)
	now := b.imageNow()
	if now.name == imageNone {
		return hal.ImageSet{Name: imageNone, Called: imageNone, Triggers: trigCapsOf(now.caps), Needs: []string{"sram"}, ReloadCost: imageReload}
	}
	return hal.ImageSet{Name: imageName(now.name), Called: imageCalled(now.name), Features: []string{FeatureOf(now.name)}, Triggers: trigCapsOf(now.caps), Needs: []string{"sram"}, ReloadCost: imageReload}
}

// Load loads the image that has every feature asked: each image has one, so
// one feature (or none: the general image), as every load the core asks
// for is made (loadFresh: the fabric halted, the capabilities probed, the
// panel scan written again and the converters brought up). The loader
// refuses an image the build lacks. OWNER, LONG.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-231
func (i *imagesFacet) Load(_ context.Context, features []string) error {
	want, err := imageOf(features)
	if err != nil {
		return err
	}
	return (*Board)(i).loadFresh(want)
}

// imageOf is the image with the features asked.
// TRLC-LINKS: REQ-SDS-005
func imageOf(features []string) (string, error) {
	want := ImageGeneral
	switch {
	case len(features) > 1:
		return "", hal.Refuse("FPGA image", "no image has "+features[0]+" and "+features[1]+" together")
	case len(features) == 1:
		k := slices.IndexFunc(imageFeatures, func(f struct{ image, feature string }) bool { return f.feature == features[0] })
		if k < 0 {
			return "", hal.Refuse("FPGA image", "no image has "+features[0])
		}
		want = imageFeatures[k].image
	}
	return want, nil
}

// loadFresh loads image as the engine's image switch does: the fabric
// halted, the image configured, its capabilities probed, the panel scan's
// settings written again and the converters brought up on it. OWNER, LONG.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-231
func (b *Board) loadFresh(image string) error {
	if b.images == nil {
		return hal.Refuse("FPGA image", "no image loader is attached")
	}
	b.peakOff()
	for try := range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), haltTimeout)
		err := b.mem.Halt(ctx)
		cancel()
		b.beat()
		if err == nil {
			break
		}
		// a fabric that does not halt is one to load anew, not to keep
		b.logf("engine: halt before loading the %s image (try %d): %v", imageName(image), try+1, err)
	}
	if err := b.LoadImage(image); err != nil {
		return fmt.Errorf("the %s image: %w", imageName(image), err)
	}
	b.beat()
	b.reprobe()
	b.beat()
	b.StartConverters("loading the "+imageName(image)+" image", b.reloadImage)
	if b.imageLoaded != image { // the converters' recovery loaded it again, and failed
		return fmt.Errorf("the %s image did not load again", imageName(image))
	}
	return nil
}

// reprobe reads the loaded image's capabilities and writes the panel scan
// settings again, as after every load.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-022
func (b *Board) reprobe() {
	b.ProbeImage(b.logf)
	if err := b.ApplyPanelScan(); err != nil {
		b.logf("engine: panel scan: %v", err)
	}
}

// reloadImage configures the image last asked for again (a converter recovery): the one
// in use, or the one whose last load failed.
// OWNER, LONG.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-231
func (b *Board) reloadImage() error {
	if b.images == nil {
		return errNoReload
	}
	if err := b.LoadImage(b.imageWanted); err != nil {
		return err
	}
	b.beat()
	b.reprobe()
	return nil
}
