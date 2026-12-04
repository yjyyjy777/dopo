package main

import (
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

func main() {
	srcImg, err := buildTransparentAppIcon("build/chenyao_logo.png", 1024)
	if err != nil {
		panic(fmt.Errorf("生成应用图标失败: %w", err))
	}

	img256 := resizeAreaAverage(srcImg, 256)

	_ = os.MkdirAll("build/windows", 0755)
	for _, outPath := range []string{"build/appicon.png", "frontend/dist/appicon.png"} {
		f, err := os.Create(outPath)
		if err != nil {
			panic(err)
		}
		if err := png.Encode(f, img256); err != nil {
			f.Close()
			panic(err)
		}
		f.Close()
	}

	rs := winres.ResourceSet{}

	icon, err := winres.NewIconFromImages([]image.Image{
		img256,
		resizeAreaAverage(srcImg, 128),
		resizeAreaAverage(srcImg, 64),
		resizeAreaAverage(srcImg, 48),
		resizeAreaAverage(srcImg, 32),
		resizeAreaAverage(srcImg, 16),
	})
	if err != nil {
		panic(err)
	}

	icoFile, err := os.Create(filepath.Join("build", "windows", "icon.ico"))
	if err == nil {
		_ = icon.SaveICO(icoFile)
		icoFile.Close()
	}

	if err := rs.SetIcon(winres.ID(3), icon); err != nil {
		panic(err)
	}

	vi := version.Info{
		FileVersion:    [4]uint16{1, 2, 0, 0},
		ProductVersion: [4]uint16{1, 2, 0, 0},
	}
	vi.Set(version.LangDefault, version.CompanyName, "ChenYao Technology Co., Ltd.")
	vi.Set(version.LangDefault, version.FileDescription, "dopo - Android MDM Device Owner / Profile Owner 批量部署工具")
	vi.Set(version.LangDefault, version.ProductName, "dopo MDM Provisioning Tool")
	vi.Set(version.LangDefault, version.InternalName, "dopo")
	vi.Set(version.LangDefault, version.OriginalFilename, "dopo.exe")
	vi.Set(version.LangDefault, version.LegalCopyright, "Copyright © 2026 ChenYao Technology Co., Ltd.")
	rs.SetVersionInfo(vi)

	rs.SetManifest(winres.AppManifest{
		Identity: winres.AssemblyIdentity{
			Name:    "dopo.mdm.provisioner",
			Version: [4]uint16{1, 2, 0, 0},
		},
		Description:                  "dopo Android MDM Provisioning Tool",
		UseCommonControlsV6:          true,
		ExecutionLevel:               winres.AsInvoker,
		DPIAwareness:                 winres.DPIPerMonitorV2,
		SegmentHeap:                  true,
		LongPathAware:                true,
		PrinterDriverIsolation:       true,
		HighResolutionScrollingAware: true,
	})

	outSyso, err := os.Create("rsrc_windows_amd64.syso")
	if err != nil {
		panic(err)
	}
	defer outSyso.Close()

	if err := rs.WriteObject(outSyso, winres.ArchAMD64); err != nil {
		panic(err)
	}

	fmt.Println("Generated pure transparent ChenYao appicon.png, icon.ico, and rsrc_windows_amd64.syso successfully.")
}

// buildTransparentAppIcon 提取源图上半部分六边形 C 图形（剔除底部文字），保留 100% 纯透明背景与镂空 C 通道，深浅背景自适应透底
func buildTransparentAppIcon(logoPath string, canvasSize int) (*image.NRGBA, error) {
	f, err := os.Open(logoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	raw, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}

	b := raw.Bounds()
	w, h := b.Dx(), b.Dy()
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	maxLogoY := int(float64(h) * 0.59)

	minX, minY := w, h
	maxX, maxY := 0, 0
	for y := 0; y < maxLogoY; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBAModel.Convert(raw.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
			if c.A > 8 {
				src.SetNRGBA(x, y, harmonizeBlueForAllThemes(c))
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}

	if maxX <= minX || maxY <= minY {
		return nil, fmt.Errorf("未在 %s 上半区域检测到有效图形像素", logoPath)
	}

	emblemW := float64(maxX - minX + 1)
	emblemH := float64(maxY - minY + 1)
	emblemSpan := math.Max(emblemW, emblemH)
	emblemCX := float64(minX+maxX) * 0.5
	emblemCY := float64(minY+maxY) * 0.5

	out := image.NewNRGBA(image.Rect(0, 0, canvasSize, canvasSize))
	sf := float64(canvasSize)
	// 纯透明底图标：图形饱满占画布 90%，保留 5% 抗锯齿安全边距
	targetEmblemSize := sf * 0.90
	emblemScale := emblemSpan / targetEmblemSize

	for y := 0; y < canvasSize; y++ {
		for x := 0; x < canvasSize; x++ {
			sx := emblemCX + (float64(x)+0.5-sf*0.5)*emblemScale
			sy := emblemCY + (float64(y)+0.5-sf*0.5)*emblemScale
			fg := sampleBilinear(src, sx, sy)
			if fg.A > 0 {
				out.SetNRGBA(x, y, fg)
			}
		}
	}

	return out, nil
}

// harmonizeBlueForAllThemes 调校为在纯黑底色与纯白底色上都高对比度通透显色的科技蓝 (#2563EB -> #3B82F6 -> #60A5FA)
func harmonizeBlueForAllThemes(c color.NRGBA) color.NRGBA {
	r := float64(c.R) / 255.0
	g := float64(c.G) / 255.0
	b := float64(c.B) / 255.0

	lum := 0.22*r + 0.50*g + 0.28*b
	t := clamp((lum-0.25)/0.40, 0, 1)

	var nr, ng, nb float64
	if t < 0.5 {
		k := t / 0.5
		nr = lerp(37, 59, k)
		ng = lerp(99, 130, k)
		nb = lerp(235, 246, k)
	} else {
		k := (t - 0.5) / 0.5
		nr = lerp(59, 96, k)
		ng = lerp(130, 165, k)
		nb = lerp(246, 250, k)
	}

	return color.NRGBA{
		R: uint8(clamp(nr*0.75+float64(c.R)*0.25, 0, 255)),
		G: uint8(clamp(ng*0.75+float64(c.G)*0.25, 0, 255)),
		B: uint8(clamp(nb*0.80+float64(c.B)*0.20, 0, 255)),
		A: c.A,
	}
}

func sampleBilinear(img *image.NRGBA, x, y float64) color.NRGBA {
	b := img.Bounds()
	if x < float64(b.Min.X)-1 || x > float64(b.Max.X) || y < float64(b.Min.Y)-1 || y > float64(b.Max.Y) {
		return color.NRGBA{}
	}
	x0 := int(math.Floor(x - 0.5))
	y0 := int(math.Floor(y - 0.5))
	fx := (x - 0.5) - float64(x0)
	fy := (y - 0.5) - float64(y0)

	get := func(px, py int) color.NRGBA {
		if px < b.Min.X || px >= b.Max.X || py < b.Min.Y || py >= b.Max.Y {
			return color.NRGBA{}
		}
		return img.NRGBAAt(px, py)
	}

	c00 := get(x0, y0)
	c10 := get(x0+1, y0)
	c01 := get(x0, y0+1)
	c11 := get(x0+1, y0+1)

	w00 := (1 - fx) * (1 - fy)
	w10 := fx * (1 - fy)
	w01 := (1 - fx) * fy
	w11 := fx * fy

	a00 := float64(c00.A) * w00
	a10 := float64(c10.A) * w10
	a01 := float64(c01.A) * w01
	a11 := float64(c11.A) * w11
	sumA := a00 + a10 + a01 + a11
	if sumA <= 0.5 {
		return color.NRGBA{}
	}

	r := (float64(c00.R)*a00 + float64(c10.R)*a10 + float64(c01.R)*a01 + float64(c11.R)*a11) / sumA
	g := (float64(c00.G)*a00 + float64(c10.G)*a10 + float64(c01.G)*a01 + float64(c11.G)*a11) / sumA
	bl := (float64(c00.B)*a00 + float64(c10.B)*a10 + float64(c01.B)*a01 + float64(c11.B)*a11) / sumA

	return color.NRGBA{
		R: uint8(clamp(r, 0, 255)),
		G: uint8(clamp(g, 0, 255)),
		B: uint8(clamp(bl, 0, 255)),
		A: uint8(clamp(sumA, 0, 255)),
	}
}

func resizeAreaAverage(src *image.NRGBA, dstSize int) *image.NRGBA {
	srcW := src.Bounds().Dx()
	srcH := src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstSize, dstSize))

	scaleX := float64(srcW) / float64(dstSize)
	scaleY := float64(srcH) / float64(dstSize)

	for dy := 0; dy < dstSize; dy++ {
		sy0 := int(math.Floor(float64(dy) * scaleY))
		sy1 := int(math.Ceil(float64(dy+1) * scaleY))
		if sy1 > srcH {
			sy1 = srcH
		}
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		for dx := 0; dx < dstSize; dx++ {
			sx0 := int(math.Floor(float64(dx) * scaleX))
			sx1 := int(math.Ceil(float64(dx+1) * scaleX))
			if sx1 > srcW {
				sx1 = srcW
			}
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}

			var sumR, sumG, sumB, sumA, count float64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					c := src.NRGBAAt(sx, sy)
					a := float64(c.A) / 255.0
					sumR += float64(c.R) * a
					sumG += float64(c.G) * a
					sumB += float64(c.B) * a
					sumA += float64(c.A)
					count++
				}
			}
			if count == 0 || sumA == 0 {
				continue
			}
			avgA := sumA / count
			alphaRatio := sumA / 255.0
			dst.SetNRGBA(dx, dy, color.NRGBA{
				R: uint8(clamp(sumR/alphaRatio, 0, 255)),
				G: uint8(clamp(sumG/alphaRatio, 0, 255)),
				B: uint8(clamp(sumB/alphaRatio, 0, 255)),
				A: uint8(clamp(avgA, 0, 255)),
			})
		}
	}
	return dst
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
