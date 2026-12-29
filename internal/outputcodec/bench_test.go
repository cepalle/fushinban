// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"context"
	"fmt"
	"testing"
)

func BenchmarkOutputMutualization(b *testing.B) {
	const hostCount = 100
	hosts := make([]string, hostCount)
	outputs := make([]string, hostCount)
	samples := make([][]byte, 24)
	var rawTotal int
	for i := range hostCount {
		hosts[i] = fmt.Sprintf("prod-app-%04d", i)
		outputs[i] = makeSyntheticCustomOutput(hosts[i], i)
		rawTotal += len(outputs[i])
		if i < len(samples) {
			samples[i] = []byte(outputs[i])
		}
	}
	fk := FamilyKey("service", "check_custom_bench", "Bench")
	dict, err := TrainDictionary(fk, samples)
	if err != nil {
		b.Fatalf("TrainDictionary: %v", err)
	}

	standaloneCodec, err := NewCodec(CodecOptions{})
	if err != nil {
		b.Fatalf("NewCodec standalone: %v", err)
	}
	defer standaloneCodec.Close()

	dictCodec, err := NewCodec(CodecOptions{})
	if err != nil {
		b.Fatalf("NewCodec dict: %v", err)
	}
	defer dictCodec.Close()
	if err := dictCodec.RegisterDictionary(dict); err != nil {
		b.Fatalf("RegisterDictionary: %v", err)
	}

	var compactPrivTotal, standaloneTotal, dictTotal int
	standaloneBlobs := make([][]byte, hostCount)
	dictBlobs := make([][]byte, hostCount)
	compacted := make([]CompactText, hostCount)
	for i := range hostCount {
		compacted[i] = Compact(outputs[i], hosts[i])
		compactPrivTotal += compacted[i].PrivateBytes()
		_, sBlob, _ := standaloneCodec.Encode(fk, outputs[i])
		standaloneBlobs[i] = sBlob
		standaloneTotal += len(sBlob)
		_, dBlob, _ := dictCodec.Encode(fk, outputs[i])
		dictBlobs[i] = dBlob
		dictTotal += len(dBlob)
	}

	b.Run("Raw_Read", func(b *testing.B) {
		var sink, idx int
		for b.Loop() {
			sink += len(outputs[idx%hostCount])
			idx++
		}
		b.ReportMetric(float64(rawTotal)/hostCount, "bytes/obj")
		_ = sink
	})

	b.Run("CompactText_Build", func(b *testing.B) {
		var sink CompactText
		idx := 0
		for b.Loop() {
			i := idx % hostCount
			idx++
			sink = Compact(outputs[i], hosts[i])
		}
		b.ReportMetric(float64(compactPrivTotal)/hostCount, "bytes/obj")
		_ = sink
	})

	b.Run("CompactText_String", func(b *testing.B) {
		var sink string
		idx := 0
		for b.Loop() {
			sink = compacted[idx%hostCount].String()
			idx++
		}
		b.ReportMetric(float64(compactPrivTotal)/hostCount, "bytes/obj")
		_ = sink
	})

	b.Run("StandaloneZstd_Encode", func(b *testing.B) {
		idx := 0
		for b.Loop() {
			_, _, _ = standaloneCodec.Encode(fk, outputs[idx%hostCount])
			idx++
		}
		b.ReportMetric(float64(standaloneTotal)/hostCount, "bytes/obj")
	})

	b.Run("StandaloneZstd_Decode", func(b *testing.B) {
		ctx := context.Background()
		idx := 0
		for b.Loop() {
			if _, err := standaloneCodec.Decode(ctx, 0, standaloneBlobs[idx%hostCount]); err != nil {
				b.Fatal(err)
			}
			idx++
		}
		b.ReportMetric(float64(standaloneTotal)/hostCount, "bytes/obj")
	})

	b.Run("FamilyDictZstd_Encode", func(b *testing.B) {
		idx := 0
		for b.Loop() {
			_, _, _ = dictCodec.Encode(fk, outputs[idx%hostCount])
			idx++
		}
		b.ReportMetric(float64(dictTotal)/hostCount, "bytes/obj")
	})

	b.Run("FamilyDictZstd_Decode", func(b *testing.B) {
		ctx := context.Background()
		idx := 0
		for b.Loop() {
			if _, err := dictCodec.Decode(ctx, dict.ID, dictBlobs[idx%hostCount]); err != nil {
				b.Fatal(err)
			}
			idx++
		}
		b.ReportMetric(float64(dictTotal)/hostCount, "bytes/obj")
	})
}

func BenchmarkOutputMutualizationConcurrent20Pollers(b *testing.B) {
	const (
		families   = 8
		hostPerFam = 25
	)
	codec, err := NewCodec(CodecOptions{})
	if err != nil {
		b.Fatalf("NewCodec: %v", err)
	}
	defer codec.Close()

	fks := make([]string, families)
	dictIDs := make([]int32, families)
	outputs := make([][]string, families)
	blobs := make([][][]byte, families)
	for f := range families {
		fks[f] = FamilyKey("service", fmt.Sprintf("check_custom_fam_%d", f), "Fam")
		outputs[f] = make([]string, hostPerFam)
		samples := make([][]byte, 20)
		for h := range hostPerFam {
			outputs[f][h] = makeSyntheticCustomOutput(fmt.Sprintf("poller-%02d-host-%03d", f, h), f*100+h)
			if h < len(samples) {
				samples[h] = []byte(outputs[f][h])
			}
		}
		d, err := TrainDictionary(fks[f], samples)
		if err != nil {
			b.Fatalf("TrainDictionary(%s): %v", fks[f], err)
		}
		if err := codec.RegisterDictionary(d); err != nil {
			b.Fatalf("RegisterDictionary(%s): %v", fks[f], err)
		}
		dictIDs[f] = d.ID
		blobs[f] = make([][]byte, hostPerFam)
		for h := range hostPerFam {
			_, blob, ok := codec.Encode(fks[f], outputs[f][h])
			if !ok {
				b.Fatalf("Encode(%s, %d) failed", fks[f], h)
			}
			blobs[f][h] = blob
		}
	}

	b.SetParallelism(20)
	b.Run("Encode_20Pollers", func(b *testing.B) {
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			i := 0
			for pb.Next() {
				f := i % families
				h := (i / families) % hostPerFam
				_, _, _ = codec.Encode(fks[f], outputs[f][h])
				i++
			}
		})
	})

	b.Run("Decode_20Pollers", func(b *testing.B) {
		ctx := context.Background()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			i := 0
			for pb.Next() {
				f := i % families
				h := (i / families) % hostPerFam
				if _, err := codec.Decode(ctx, dictIDs[f], blobs[f][h]); err != nil {
					b.Fatal(err)
				}
				i++
			}
		})
	})
}
