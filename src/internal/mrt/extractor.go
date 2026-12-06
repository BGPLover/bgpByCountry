package mrt

import (
	"bufio"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"

	"bgpTableExtratTool/internal/logx"
	"bgpTableExtratTool/internal/prefixset"
)

type GroupMask struct {
	Bit  uint64
	ASNs []uint32
}

type Stats struct {
	Records    uint64
	RIBRecords uint64
	RIBEntries uint64
	Matches    uint64
	Announced  uint64
	Withdrawn  uint64
	ParseErrs  uint64
}

type counters struct {
	records    atomic.Uint64
	ribRecords atomic.Uint64
	ribEntries atomic.Uint64
	matches    atomic.Uint64
	updateMsgs atomic.Uint64
	announced  atomic.Uint64
	withdrawn  atomic.Uint64
	peerTables atomic.Uint64
	bytesIn    atomic.Uint64
	parseErrs  atomic.Uint64
}

type Extractor struct {
	capture      *prefixset.Capture
	asnBits      map[uint32]uint64
	jobs         chan job
	pool         sync.Pool
	threads      int
	matchOrigin  bool
	applyUpdates bool
	stats        counters
	workerWG     sync.WaitGroup
}

func NewExtractor(threads int, groups []GroupMask, matchOrigin, applyUpdates bool, cap *prefixset.Capture) *Extractor {
	if threads < 1 {
		threads = 1
	}
	x := &Extractor{
		capture:      cap,
		asnBits:      make(map[uint32]uint64, 64),
		jobs:         make(chan job, threads*8),
		threads:      threads,
		matchOrigin:  matchOrigin,
		applyUpdates: applyUpdates,
	}
	for _, g := range groups {
		for _, asn := range g.ASNs {
			x.asnBits[asn] |= g.Bit
		}
	}
	x.pool.New = func() any {
		b := make([]byte, 0, 8192)
		return &b
	}
	return x
}

func (x *Extractor) getBuf(n int) []byte {
	bp := x.pool.Get().(*[]byte)
	b := *bp
	if cap(b) < n {
		return make([]byte, n)
	}
	return b[:n]
}

func (x *Extractor) putBuf(b []byte) {
	if cap(b) > 4<<20 {
		return
	}
	b = b[:0]
	x.pool.Put(&b)
}

func (x *Extractor) debugf(format string, a ...any) { logx.Debug("mrt: "+format, a...) }

func (x *Extractor) Start() {
	for i := 0; i < x.threads; i++ {
		x.workerWG.Add(1)
		go func() {
			defer x.workerWG.Done()
			for j := range x.jobs {
				x.handleJob(j)
				x.putBuf(j.data)
			}
		}()
	}
}

func (x *Extractor) Stop() {
	close(x.jobs)
	x.workerWG.Wait()
}

func (x *Extractor) Stats() Stats {
	return Stats{
		Records:    x.stats.records.Load(),
		RIBRecords: x.stats.ribRecords.Load(),
		RIBEntries: x.stats.ribEntries.Load(),
		Matches:    x.stats.matches.Load(),
		Announced:  x.stats.announced.Load(),
		Withdrawn:  x.stats.withdrawn.Load(),
		ParseErrs:  x.stats.parseErrs.Load(),
	}
}

func openArchive(p string) (io.ReadCloser, error) {
	fh, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	lower := strings.ToLower(p)
	switch {
	case strings.HasSuffix(lower, ".bz2"):
		return &compoundCloser{Reader: bufio.NewReaderSize(bzip2.NewReader(bufio.NewReaderSize(fh, 1<<20)), 1<<20), closers: []io.Closer{fh}}, nil
	case strings.HasSuffix(lower, ".gz"):
		gr, err := gzip.NewReader(bufio.NewReaderSize(fh, 1<<20))
		if err != nil {
			fh.Close()
			return nil, err
		}
		return &compoundCloser{Reader: gr, closers: []io.Closer{gr, fh}}, nil
	default:
		return fh, nil
	}
}

type compoundCloser struct {
	io.Reader
	closers []io.Closer
}

func (c *compoundCloser) Close() error {
	var first error
	for _, cl := range c.closers {
		if err := cl.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

type countingReader struct {
	r io.Reader
	n uint64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += uint64(n)
	return n, err
}

func (x *Extractor) FeedFile(ctx context.Context, localPath string, srcIdx int, format string) error {
	if format == "pch" {
		return x.feedPCHFile(ctx, localPath, srcIdx)
	}
	lr, err := openArchive(localPath)
	if err != nil {
		return fmt.Errorf("%s: %w", path.Base(localPath), err)
	}
	defer lr.Close()

	cr := &countingReader{r: bufio.NewReaderSize(lr, 1<<20)}
	hdr := make([]byte, 12)
	var (
		records int64
		peers   *peerTable
	)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if _, err := io.ReadFull(cr, hdr); err != nil {
			if err == io.EOF {
				break
			}
			if err == io.ErrUnexpectedEOF {
				x.debugf("%s: truncated header at end of file", path.Base(localPath))
				break
			}
			return fmt.Errorf("%s: %w", path.Base(localPath), err)
		}
		typ := binary.BigEndian.Uint16(hdr[4:])
		sub := binary.BigEndian.Uint16(hdr[6:])
		size := binary.BigEndian.Uint32(hdr[8:])
		if size > maxRecordSize {
			return fmt.Errorf("%s: record of %d bytes exceeds the sanity limit", path.Base(localPath), size)
		}
		buf := x.getBuf(int(size))
		if _, err := io.ReadFull(cr, buf); err != nil {
			return fmt.Errorf("%s: truncated record body: %w", path.Base(localPath), err)
		}
		if typ == TypeTableDumpV2 && sub == subPeerIndexTable {
			pt, err := parsePeerIndexTable(buf)
			if err != nil {
				x.debugf("%s: bad peer index table: %v", path.Base(localPath), err)
			} else {
				peers = pt
				x.stats.peerTables.Add(1)
			}
			x.putBuf(buf)
			records++
			continue
		}
		records++
		x.stats.records.Add(1)
		if typ == TypeTableDumpV2 {
			x.stats.ribRecords.Add(1)
		}
		x.jobs <- job{typ: typ, sub: sub, data: buf, peers: peers, source: path.Base(localPath), srcIdx: srcIdx}
	}
	x.stats.bytesIn.Add(cr.n)
	logx.Info("parsed %s: %s compressed, %d MRT records", path.Base(localPath), logx.HumanBytes(cr.n), records)
	return nil
}

func OpenArchive(p string) (io.ReadCloser, error) { return openArchive(p) }

func HumanBytes(n uint64) string { return logx.HumanBytes(n) }
