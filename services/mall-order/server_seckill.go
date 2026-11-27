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
	ord, err := s.store.CreateSeckillOrder(ctx, req.GetTenantId(), req.GetVoucher(), req.GetGoodsId(), req.GetPriceCent(), req.GetFaceValueCent(), req.GetBonusCent(), int8(req.GetItemType()))
	if err != nil {
		return nil, toGRPCError(err)
	}
	return toProtoOrder(ord), nil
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
