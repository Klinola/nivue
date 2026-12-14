// Command winres writes the Windows resources for the desktop app: icon,
// version information and manifest, as a .syso file the Go linker picks up.
//
//	go run ./tools/winres -icon app/frontend/icon.png -version 0.1.0 -o app/rsrc_windows_amd64.syso
package main

import (
	"flag"
	"image"
	_ "image/png"
	"log"
	"os"
	"strings"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

func main() {
	iconPath := flag.String("icon", "", "square PNG, at least 256×256")
	ver := flag.String("version", "0.0.0", "product version")
	out := flag.String("o", "", "output .syso file")
	flag.Parse()
	if *iconPath == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}

	f, err := os.Open(*iconPath)
	if err != nil {
		log.Fatal(err)
	}
	img, _, err := image.Decode(f)
	f.Close()
	if err != nil {
		log.Fatal(err)
	}
	icon, err := winres.NewIconFromResizedImage(img, nil)
	if err != nil {
		log.Fatal(err)
	}

	rs := winres.ResourceSet{}
	// Resource ID 3 is where Wails looks for the application icon.
	if err := rs.SetIcon(winres.RT_ICON, icon); err != nil {
		log.Fatal(err)
	}
	rs.SetManifest(winres.AppManifest{
		Identity:            winres.AssemblyIdentity{Name: "nivue"},
		Description:         "nivue",
		DPIAwareness:        winres.DPIPerMonitorV2,
		UseCommonControlsV6: true,
	})

	v := version.Info{}
	clean := strings.TrimPrefix(*ver, "v")
	v.SetFileVersion(clean)
	v.SetProductVersion(clean)
	for k, val := range map[string]string{
		version.ProductName:      "nivue",
		version.FileDescription:  "nivue",
		version.CompanyName:      "nivue",
		version.LegalCopyright:   "Apache License 2.0",
		version.OriginalFilename: "nivue-app.exe",
	} {
		v.Set(0, k, val)
	}
	rs.SetVersionInfo(v)

	o, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	if err := rs.WriteObject(o, winres.ArchAMD64); err != nil {
		log.Fatal(err)
	}
	if err := o.Close(); err != nil {
		log.Fatal(err)
	}
}
