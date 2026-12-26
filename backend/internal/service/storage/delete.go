package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// DeleteOutcome 是「删除 + 复核」的结论。
//
// 只有 Gone 允许调用方删记录行：Unverified 意味着对象可能还在，
// 删掉行就等于放弃对象的唯一定位线索（这正是本次整改要消灭的形态）。
type DeleteOutcome string

const (
	// DeleteGone 表示复核确认对象已不存在（本次删掉或本来就没有）。
	DeleteGone DeleteOutcome = "gone"
	// DeleteUnverified 表示无法确认删除是否生效（对象仍在 / 复核失败 / 桶不可用）。
	DeleteUnverified DeleteOutcome = "unverified"
)

// VerifiedDeleteResult 是批量删除复核中单条对象的结论。
type VerifiedDeleteResult struct {
	Ref     Ref
	Outcome DeleteOutcome
	Err     error
}

// DeleteRefVerified 按记录删除对象，并用 Head 复核结果。
//
// 与旧 DeleteRef 的区别只有一条，但它是本次整改的核心：
// **Delete 的返回码不参与判定**。云存储的 404 既可能是「已经不存在」，
// 也可能是「删错了桶」「网关/CDN 拦截」「桶名写错」—— 后者按旧契约会被当成成功，
// 结果是 DB 行被删、对象永久留在旧桶且再无任何线索。
//
// 顺序固定为 CheckBucket → Delete → Head：
//   - CheckBucket 先排除「桶不存在 / 版本控制」这两种「看起来删掉了」的形态；
//   - Delete 的错误被刻意忽略（对象可能本来就不在，或请求已生效但响应丢失）；
//   - Head 是唯一判据：404 → Gone，其余（含 200/403/网络错误）→ Unverified。
//
// 返回的 error 恒与 outcome 语义一致：Gone 时 err == nil，Unverified 时 err != nil
// （包 ErrDeleteUnverified，便于调用方与告警统一分类）。
func DeleteRefVerified(ctx context.Context, ref Ref) (DeleteOutcome, error) {
	st, err := ForRef(ref)
	if err != nil {
		return DeleteUnverified, err
	}
	state, err := st.CheckBucket(ctx)
	if err != nil {
		return DeleteUnverified, err
	}
	return deleteRefWithBucketState(ctx, st, ref, state)
}

// deleteRefWithBucketState 是 DeleteRefVerified 在已取得桶状态后的执行部分。
func deleteRefWithBucketState(ctx context.Context, st Store, ref Ref, state BucketState) (DeleteOutcome, error) {
	if !state.Exists {
		return DeleteUnverified, fmt.Errorf("%w: 桶 %s 不存在", ErrBackendGone, quoteName(ref.Bucket))
	}
	if state.Versioned {
		// 版本控制下 Delete 只产生 delete marker：Head 看不到旧版本，但数据与账单都还在。
		// 这一档必须显式拦住，否则「复核通过」本身就是假的。
		return DeleteUnverified, fmt.Errorf("%w: 桶 %s 开启版本控制，删除只产生删除标记",
			ErrDeleteUnverified, quoteName(ref.Bucket))
	}

	// 删除错误刻意不参与判定：见函数注释。
	delErr := st.Delete(ctx, ref.Key)

	if _, herr := st.Head(ctx, ref.Key); herr == nil {
		if delErr != nil {
			return DeleteUnverified, fmt.Errorf("%w: %s/%s/%s（删除请求失败: %v）",
				ErrDeleteUnverified, ref.Backend, ref.Bucket, ref.Key, delErr)
		}
		return DeleteUnverified, fmt.Errorf("%w: %s/%s/%s 仍然存在",
			ErrDeleteUnverified, ref.Backend, ref.Bucket, ref.Key)
	} else if !errors.Is(herr, ErrObjectNotFound) {
		return DeleteUnverified, fmt.Errorf("%w: 复核失败: %v", ErrDeleteUnverified, herr)
	}
	return DeleteGone, nil
}

// deleteRefsConcurrency 是批量删除的外部请求并发上限。
const deleteRefsConcurrency = 8

// DeleteRefsVerified 对一批对象执行与 DeleteRefVerified 相同的「删除 + 复核」，
// 但同一桶只做一次 CheckBucket，并把 Delete/Head 并发执行。
//
// 不缓存桶状态跨调用：桶配置/权限可能发生变化，缓存只在一批内生效，
// 既消除单对象 3 次串行请求的放大，也不会让长期运行的进程持有过期状态。
func DeleteRefsVerified(ctx context.Context, refs []Ref) []VerifiedDeleteResult {
	results := make([]VerifiedDeleteResult, len(refs))
	if len(refs) == 0 {
		return results
	}
	type bucketKey struct{ backend, bucket string }
	type checkedBucket struct {
		state BucketState
		err   error
	}
	type target struct {
		idx   int
		ref   Ref
		st    Store
		state BucketState
		cerr  error
	}
	targets := make([]target, 0, len(refs))
	states := map[bucketKey]checkedBucket{}
	for i, ref := range refs {
		results[i].Ref = ref
		st, err := ForRef(ref)
		if err != nil {
			results[i].Outcome = DeleteUnverified
			results[i].Err = err
			continue
		}
		key := bucketKey{backend: ref.Backend, bucket: ref.Bucket}
		cb, ok := states[key]
		if !ok {
			cb.state, cb.err = st.CheckBucket(ctx)
			states[key] = cb
		}
		targets = append(targets, target{idx: i, ref: ref, st: st, state: cb.state, cerr: cb.err})
	}
	sem := make(chan struct{}, deleteRefsConcurrency)
	var wg sync.WaitGroup
	for _, t := range targets {
		t := t
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if t.cerr != nil {
				results[t.idx].Outcome = DeleteUnverified
				results[t.idx].Err = t.cerr
				return
			}
			out, err := deleteRefWithBucketState(ctx, t.st, t.ref, t.state)
			results[t.idx].Outcome = out
			results[t.idx].Err = err
		}()
	}
	wg.Wait()
	return results
}
