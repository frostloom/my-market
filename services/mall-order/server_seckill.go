package main

import (
	"context"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func (s *orderServer) requireSeckillToken(ctx context.Context) error {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get(controlplane.MetadataKey)
	if len(values) != 1 || !controlplane.Valid(values[0], s.internalToken) {
		return status.Error(codes.Unauthenticated, "control plane token required")
	}
	return nil
}

func (s *orderServer) CreateSeckillOrder(ctx context.Context, req *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
	if err := s.requireSeckillToken(ctx); err != nil {
		return nil, err
	}
	// Validate before narrowing int32 to int8: 257 must not wrap into ship=1.
	if req.GetItemType() != typeGeneral && req.GetItemType() != typeCredit {
		return nil, toGRPCError(mallerr.E(mallerr.CodeInvalidParam, false, "秒杀履约类型无效"))
	}
	switch req.GetPolicyVersion() {
	case 0, 1:
		// Legacy request: none of the managed-only fields may be set.
		if err := requireNoManagedFields(req); err != nil {
			return nil, toGRPCError(err)
		}
		ord, err := s.store.CreateSeckillOrder(ctx, req.GetTenantId(), req.GetVoucher(), req.GetGoodsId(), req.GetPriceCent(), req.GetFaceValueCent(), req.GetBonusCent(), int8(req.GetItemType()))
		if err != nil {
			return nil, toGRPCError(err)
		}
		return toProtoOrder(ord), nil
	case 2:
		snapshot, err := managedSnapshotFromReq(req)
		if err != nil {
			return nil, toGRPCError(err)
		}
		ord, err := s.store.CreateManagedSeckillOrder(ctx, snapshot)
		if err != nil {
			return nil, toQuoteGRPCError(err)
		}
		return toProtoOrder(ord), nil
	default:
		return nil, toGRPCError(mallerr.E(mallerr.CodeInvalidParam, false, "秒杀受理策略版本非法"))
	}
}

// requireNoManagedFields rejects a legacy request that mixes in managed-only
// acceptance fields instead of silently ignoring them.
func requireNoManagedFields(req *mallv1.CreateSeckillOrderReq) error {
	if req.GetEventId() != "" || req.GetActivityId() != 0 || req.GetAllocationId() != 0 ||
		req.GetPromotionVersion() != 0 || req.GetAcceptedAtMs() != 0 || req.GetStartAtMs() != 0 ||
		req.GetEndAtMs() != 0 || req.GetOrdinaryPriceCent() != 0 {
		return mallerr.E(mallerr.CodeInvalidParam, false, "legacy 秒杀请求不得混入 managed 受理字段")
	}
	return nil
}

// managedSnapshotFromReq builds the complete policy2 acceptance snapshot; the
// core re-validates every field and the frozen prepare intent before any write.
func managedSnapshotFromReq(req *mallv1.CreateSeckillOrderReq) (ManagedSeckillSnapshot, error) {
	if req.GetPolicyVersion() != 2 || req.GetEventId() == "" || req.GetActivityId() == 0 ||
		req.GetAllocationId() == 0 || req.GetPromotionVersion() == 0 || req.GetAcceptedAtMs() == 0 ||
		req.GetStartAtMs() == 0 || req.GetEndAtMs() == 0 || req.GetOrdinaryPriceCent() == 0 {
		return ManagedSeckillSnapshot{}, mallerr.E(mallerr.CodeInvalidParam, false, "managed 秒杀受理快照不完整")
	}
	return ManagedSeckillSnapshot{
		EventID: req.GetEventId(), Voucher: req.GetVoucher(),
		TenantID: req.GetTenantId(), ActivityID: req.GetActivityId(), AllocationID: req.GetAllocationId(),
		GoodsID: req.GetGoodsId(), PromotionVersion: req.GetPromotionVersion(), PolicyVersion: 2,
		AcceptedAtMS: req.GetAcceptedAtMs(), StartAtMS: req.GetStartAtMs(), EndAtMS: req.GetEndAtMs(),
		OrdinaryPriceCent: req.GetOrdinaryPriceCent(), SeckillPriceCent: req.GetPriceCent(),
		FaceValueCent: req.GetFaceValueCent(), BonusCent: req.GetBonusCent(), ItemType: int8(req.GetItemType()),
	}, nil
}

func (s *orderServer) GetSeckillOrderState(ctx context.Context, req *mallv1.GetSeckillOrderStateReq) (*mallv1.SeckillOrderStateReply, error) {
	if err := s.requireSeckillToken(ctx); err != nil {
		return nil, err
	}
	exists, state, reason, kind, err := s.store.SeckillOrderState(ctx, req.GetOrderNo())
	if err != nil {
		return nil, toGRPCError(err)
	}
	return &mallv1.SeckillOrderStateReply{Exists: exists, Status: state, ClosedReason: reason, Kind: int32(kind)}, nil
}

func (s *orderServer) ExpireSeckillOrder(ctx context.Context, req *mallv1.ExpireSeckillOrderReq) (*mallv1.ExpireSeckillOrderReply, error) {
	if err := s.requireSeckillToken(ctx); err != nil {
		return nil, err
	}
	expired, state, reason, err := s.store.ExpireSeckillOrder(ctx, req.GetOrderNo())
	if err != nil {
		return nil, toGRPCError(err)
	}
	return &mallv1.ExpireSeckillOrderReply{Expired: expired, Status: state, ClosedReason: reason}, nil
}

// NormalizeLegacySeckillOrder is the internal legacy-M normalization entry. The
// exactly-one control token is verified BEFORE any SQL; a nil/invalid request is
// rejected only after the auth check. The request supplies only the order number
// and the canonical cutover id — never a tenant, price, source or D.
func (s *orderServer) NormalizeLegacySeckillOrder(ctx context.Context, req *mallv1.NormalizeLegacySeckillOrderReq) (*mallv1.OrderReply, error) {
	if err := s.requireSeckillToken(ctx); err != nil {
		return nil, err
	}
	if req == nil || req.GetOrderNo() == "" || req.GetCutoverId() == 0 {
		return nil, toGRPCError(mallerr.E(mallerr.CodeInvalidParam, false, "归一化请求缺 order_no/cutover_id"))
	}
	ord, err := s.store.NormalizeLegacySeckillOrder(ctx, req.GetOrderNo(), req.GetCutoverId())
	if err != nil {
		return nil, toQuoteGRPCError(err)
	}
	return toProtoOrder(ord), nil
}
