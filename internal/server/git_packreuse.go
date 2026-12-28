package bleephub

import (
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sort"

	"github.com/e6qu/bleephub/gitstore"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/hash"
	"github.com/go-git/go-git/v5/plumbing/storer"
)

// Pack reuse: answer a fetch with the packfile bytes storage already wrote,
// turning a clone's CPU cost from "delta-compress the repository" into "checksum
// the bytes on the way out". A pack's entry region is position-independent
// (OFS_DELTA names its base by backward distance, REF_DELTA by object id), so
// several stored entry regions concatenate behind one header, followed by
// whatever objects the answer still owes, closed with a fresh checksum.
//
// Two conditions, both checked against the enumeration plan, not the request:
//   - Nothing leaks: every object of every reused pack is in the plan, so a
//     filtered/shallow/partial clone is never handed objects it did not ask for.
//   - Nothing is missing: objects the reused packs do not supply are written after them.
//
// Self-containment needs no check: go-git resolves a delta base within its own
// packfile, so a pack with an external base would already fail every read.
// When no stored pack qualifies (the ordinary incremental fetch) the encoder
// answers as before, at the cost of a search over a small window.

// gitPackHeaderSize is the twelve-byte packfile header ("PACK", version, count).
const gitPackHeaderSize = 12

// gitPackTrailerSize is the closing checksum, one object id wide.
const gitPackTrailerSize = len(plumbing.ZeroHash)

// gitStoredPack is one packfile: the objects its index lists and its file size.
type gitStoredPack struct {
	name    string
	objects map[plumbing.Hash]bool
	size    int64
}

// gitReusablePacks considers larger packs first. It keeps object sets only for
// packs that are wholly contained in the plan and disjoint from prior choices.
func gitReusablePacks(ctx context.Context, source gitstore.PackSource, plan *gitPackPlan) ([]*gitStoredPack, error) {
	stored, err := source.StoredPacks(ctx)
	if err != nil {
		return nil, err
	}
	var candidates []gitstore.StoredPack
	wanted := len(plan.objects)
	floor := wanted - wanted/4 // ceil(3 * wanted / 4)
	reachable := 0
	for _, pack := range stored {
		if pack.Objects <= 0 || pack.Objects > wanted {
			continue
		}
		candidates = append(candidates, pack)
		reachable += min(pack.Objects, wanted-reachable)
	}
	// Even every candidate whole (overlap only reduces this) would miss the
	// coverage floor, so no object set is built.
	if reachable < floor {
		return nil, nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Objects != candidates[j].Objects {
			return candidates[i].Objects > candidates[j].Objects
		}
		return candidates[i].Name < candidates[j].Name
	})
	var chosen []*gitStoredPack
	var taken map[plumbing.Hash]bool
	for _, candidate := range candidates {
		objects, err := gitPackIndexObjects(ctx, source, candidate, plan.packed, taken)
		if err != nil {
			return nil, err
		}
		if len(objects) == 0 {
			continue
		}
		chosen = append(chosen, &gitStoredPack{name: candidate.Name, objects: objects, size: candidate.Size})
		if len(objects) == wanted {
			return chosen, nil
		}
		if taken == nil {
			taken = make(map[plumbing.Hash]bool, len(objects))
		}
		for id := range objects {
			taken[id] = true
		}
		if len(taken) == wanted {
			return chosen, nil
		}
	}
	if len(taken) < floor {
		return nil, nil
	}
	return chosen, nil
}

// gitPackIndexObjects rejects a candidate as soon as its index disagrees with
// the enumeration or the objects already supplied by other packs.
func gitPackIndexObjects(ctx context.Context, source gitstore.PackSource, pack gitstore.StoredPack, allowed, taken map[plumbing.Hash]bool) (map[plumbing.Hash]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	index, err := source.PackIndex(ctx, pack.Name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	count, err := index.Count()
	if err != nil {
		return nil, err
	}
	if count != int64(pack.Objects) {
		return nil, nil
	}
	iter, err := index.Entries()
	if err != nil {
		return nil, err
	}
	defer func() { _ = iter.Close() }()
	var objects map[plumbing.Hash]bool
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry, err := iter.Next()
		if errors.Is(err, io.EOF) {
			if len(objects) != pack.Objects {
				return nil, nil
			}
			return objects, nil
		}
		if err != nil {
			return nil, err
		}
		id := entry.Hash
		if (allowed != nil && !allowed[id]) || taken[id] || objects[id] || len(objects) == pack.Objects {
			return nil, nil
		}
		if objects == nil {
			objects = make(map[plumbing.Hash]bool, count)
		}
		objects[id] = true
	}
}

// writeGitReusedPackfile forwards a complete matching pack or assembles an
// answer from verified entry regions and the remaining objects.
func writeGitReusedPackfile(ctx context.Context, band *gitBandWriter, stor storer.EncodedObjectStorer, source gitstore.PackSource, packs []*gitStoredPack, plan *gitPackPlan) error {
	if len(packs) == 1 && len(packs[0].objects) == len(plan.objects) {
		if err := copyGitPackEntries(ctx, band.pack(), source, packs[0], true); err != nil {
			return err
		}
		band.progressf("Reusing objects: 100%% (%d/%d)\r", len(plan.objects), len(plan.objects))
		return nil
	}
	var reused map[plumbing.Hash]bool
	if len(packs) == 1 {
		reused = packs[0].objects
	} else {
		reused = make(map[plumbing.Hash]bool, len(plan.objects))
		for _, pack := range packs {
			for object := range pack.objects {
				reused[object] = true
			}
		}
	}
	remainder := make([]plumbing.Hash, 0, len(plan.objects)-len(reused))
	for _, id := range plan.objects {
		if !reused[id] {
			remainder = append(remainder, id)
		}
	}

	out := band.pack()
	digest := plumbing.Hasher{Hash: hash.New(hash.CryptoType)}
	stream := io.MultiWriter(out, digest)
	if err := writeGitPackHeader(stream, len(plan.objects)); err != nil {
		return err
	}
	copied := 0
	for _, pack := range packs {
		if err := copyGitPackEntries(ctx, stream, source, pack, false); err != nil {
			return err
		}
		copied += len(pack.objects)
		band.progressf("Reusing objects: %d%% (%d/%d)\r", copied*100/len(plan.objects), copied, len(plan.objects))
	}
	compressor := zlib.NewWriter(stream)
	for _, id := range remainder {
		encoded, err := stor.EncodedObject(plumbing.AnyObject, id)
		if err != nil {
			return err
		}
		if err := writeGitPackObject(stream, compressor, encoded); err != nil {
			return err
		}
	}
	band.progressf("Compressing objects: 100%% (%d/%d), done.\n", len(plan.objects), len(plan.objects))
	trailer := digest.Sum()
	_, err := out.Write(trailer[:])
	return err
}

// copyGitPackEntries checks the source header, contents and checksum against
// the chosen pack. When whole is set it also forwards the verified envelope.
func copyGitPackEntries(ctx context.Context, stream io.Writer, source gitstore.PackSource, pack *gitStoredPack, whole bool) error {
	checksum, valid := gitstore.StoredPackChecksum(pack.name)
	if !valid {
		return fmt.Errorf("invalid stored pack name %q", pack.name)
	}
	if pack.size <= int64(gitPackHeaderSize+gitPackTrailerSize) {
		return fmt.Errorf("pack %s is %d bytes, too short to hold entries", pack.name, pack.size)
	}
	entries := pack.size - int64(gitPackHeaderSize+gitPackTrailerSize)
	return gitstore.ReadStoredPack(ctx, source, gitstore.StoredPack{Name: pack.name, Size: pack.size}, func(reader io.Reader) error {
		digest := plumbing.Hasher{Hash: hash.New(hash.CryptoType)}
		body := io.TeeReader(reader, digest.Hash)
		var header [gitPackHeaderSize]byte
		if _, err := io.ReadFull(body, header[:]); err != nil {
			return fmt.Errorf("read header of pack %s: %w", pack.name, err)
		}
		if string(header[:4]) != "PACK" {
			return fmt.Errorf("pack %s does not start with a pack signature", pack.name)
		}
		if version := binary.BigEndian.Uint32(header[4:8]); version != gitPackVersion {
			return fmt.Errorf("pack %s is format version %d", pack.name, version)
		}
		if count := binary.BigEndian.Uint32(header[8:12]); int(count) != len(pack.objects) {
			return fmt.Errorf("pack %s holds %d entries but its index lists %d", pack.name, count, len(pack.objects))
		}
		if whole {
			if _, err := stream.Write(header[:]); err != nil {
				return err
			}
		}
		if _, err := io.CopyN(stream, body, entries); err != nil {
			return fmt.Errorf("copy entries from pack %s: %w", pack.name, err)
		}
		var trailer plumbing.Hash
		if _, err := io.ReadFull(reader, trailer[:]); err != nil {
			return fmt.Errorf("read checksum of pack %s: %w", pack.name, err)
		}
		if trailer != plumbing.NewHash(checksum) || trailer != digest.Sum() {
			return fmt.Errorf("stored pack %s failed checksum verification", pack.name)
		}
		if whole {
			_, err := stream.Write(trailer[:])
			return err
		}
		return nil
	})
}
