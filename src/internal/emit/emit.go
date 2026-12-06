package emit

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"bgpTableExtratTool/internal/config"
	"bgpTableExtratTool/internal/prefixset"
)

type nftSet struct {
	Name  string
	Type  string
	Elems []netip.Prefix
}

func NFTTable(name string, sets []nftSet) []byte {
	var b strings.Builder
	b.WriteString("table inet ")
	b.WriteString(name)
	b.WriteString(" {\n")
	for _, s := range sets {
		b.WriteString("\tset ")
		b.WriteString(s.Name)
		b.WriteString(" {\n\t\ttype ")
		b.WriteString(s.Type)
		b.WriteString("\n\t\tflags interval\n")
		if len(s.Elems) > 0 {
			b.WriteString("\t\telements = { ")
			for i, e := range s.Elems {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(e.String())
			}
			b.WriteString(" }\n")
		}
		b.WriteString("\t}\n")
	}
	b.WriteString("}\n")
	return []byte(b.String())
}

func WriteFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func Write(cfg *config.Config, snapshot prefixset.Snapshot) ([]string, error) {
	if err := os.MkdirAll(cfg.Directory, 0o755); err != nil {
		return nil, err
	}
	var summary []string
	for _, g := range cfg.Groups {
		var v4, v6 []netip.Prefix
		for p, v := range snapshot {
			if v.Groups&g.Bit == 0 {
				continue
			}
			if p.Bits() == 0 {
				continue
			}
			if p.Addr().Is4() {
				if int(p.Bits()) < cfg.MinPlen4 {
					continue
				}
				v4 = append(v4, p)
			} else {
				if int(p.Bits()) < cfg.MinPlen6 {
					continue
				}
				v6 = append(v6, p)
			}
		}
		prefixset.Sort(v4)
		v4 = prefixset.Dedupe(v4)
		prefixset.Sort(v6)
		v6 = prefixset.Dedupe(v6)

		vague4, prec4, dropped4, patched4 := prefixset.BuildTables(v4, cfg.VagueMax4)
		vague6, prec6, dropped6, patched6 := prefixset.BuildTables(v6, cfg.VagueMax6)

		dir := filepath.Join(cfg.Directory, g.ID)
		nftDir := filepath.Join(dir, "nftables")
		if err := os.MkdirAll(nftDir, 0o755); err != nil {
			return nil, err
		}

		combinedVague := append(append([]netip.Prefix{}, vague4...), vague6...)
		combinedPrec := append(append([]netip.Prefix{}, prec4...), prec6...)

		type outFile struct {
			name string
			data []byte
		}
		out := []outFile{
			{fmt.Sprintf("%sVagueTable_IPv4.txt", g.ID), prefixset.Lines(vague4)},
			{fmt.Sprintf("%sVagueTable_IPv6.txt", g.ID), prefixset.Lines(vague6)},
			{fmt.Sprintf("%sVagueTable_IPv4v6.txt", g.ID), prefixset.Lines(combinedVague)},
			{fmt.Sprintf("%sPreciesTable_IPv4.txt", g.ID), prefixset.Lines(prec4)},
			{fmt.Sprintf("%sPreciesTable_IPv6.txt", g.ID), prefixset.Lines(prec6)},
			{fmt.Sprintf("%sPreciesTable_IPv4v6.txt", g.ID), prefixset.Lines(combinedPrec)},
		}
		for _, o := range out {
			if err := WriteFileAtomic(filepath.Join(dir, o.name), o.data); err != nil {
				return nil, err
			}
		}

		if cfg.Nftables {
			tableName := g.ID + "Ranges"
			set4 := g.ID + "4"
			set6 := g.ID + "6"
			nftOut := []outFile{
				{fmt.Sprintf("%sVagueTable_IPv4_nftables.txt", g.ID), NFTTable(tableName, []nftSet{{Name: set4, Type: "ipv4_addr", Elems: vague4}})},
				{fmt.Sprintf("%sVagueTable_IPv6_nftables.txt", g.ID), NFTTable(tableName, []nftSet{{Name: set6, Type: "ipv6_addr", Elems: vague6}})},
				{fmt.Sprintf("%sVagueTable_IPv4v6_nftables.txt", g.ID), NFTTable(tableName, []nftSet{
					{Name: set4, Type: "ipv4_addr", Elems: vague4},
					{Name: set6, Type: "ipv6_addr", Elems: vague6},
				})},
				{fmt.Sprintf("%sPreciesTable_IPv4_nftables.txt", g.ID), NFTTable(tableName, []nftSet{{Name: set4, Type: "ipv4_addr", Elems: prec4}})},
				{fmt.Sprintf("%sPreciesTable_IPv6_nftables.txt", g.ID), NFTTable(tableName, []nftSet{{Name: set6, Type: "ipv6_addr", Elems: prec6}})},
				{fmt.Sprintf("%sPreciesTable_IPv4v6_nftables.txt", g.ID), NFTTable(tableName, []nftSet{
					{Name: set4, Type: "ipv4_addr", Elems: prec4},
					{Name: set6, Type: "ipv6_addr", Elems: prec6},
				})},
			}
			for _, o := range nftOut {
				if err := WriteFileAtomic(filepath.Join(nftDir, o.name), o.data); err != nil {
					return nil, err
				}
			}
		}

		summary = append(summary, fmt.Sprintf(
			"group %s (%s): ipv4 matched %d -> vague %d (patched %d uncovered smalls) / precise %d (dropped %d covered aggregates); "+
				"ipv6 matched %d -> vague %d (patched %d) / precise %d (dropped %d)",
			strings.ToUpper(g.ID), g.Name,
			len(v4), len(vague4), patched4, len(prec4), dropped4,
			len(v6), len(vague6), patched6, len(prec6), dropped6))
	}
	return summary, nil
}
