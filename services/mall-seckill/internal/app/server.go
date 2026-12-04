package app

import (
	"context"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
)

type grpcServer struct {
	mallv1.UnimplementedSeckillServiceServer
	svc *Service
}

func NewGRPCServer(svc *Service) mallv1.SeckillServiceServer { return &grpcServer{svc: svc} }
func (s *grpcServer) Buy(ctx context.Context, in *mallv1.BuyReq) (*mallv1.BuyReply, error) {
	if s.svc == nil {
		return nil, mallerr.ToGRPC(unavailable("秒杀服务不可用"))
	}
	voucher, err := s.svc.Buy(ctx, in.GetActivityId(), in.GetTenantId())
	if err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	return &mallv1.BuyReply{Voucher: voucher, Status: "queued"}, nil
}
func (s *grpcServer) ListActivities(ctx context.Context, _ *mallv1.ListActivitiesReq) (*mallv1.ListActivitiesReply, error) {
	if s.svc == nil {
		return nil, mallerr.ToGRPC(unavailable("秒杀服务不可用"))
	}
	items, err := s.svc.ListActivities(ctx)
	if err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	return &mallv1.ListActivitiesReply{Items: items}, nil
}
func (s *grpcServer) GetBuyerReservation(ctx context.Context, in *mallv1.BuyerReservationReq) (*mallv1.VoucherReply, error) {
	if s.svc == nil {
		return nil, mallerr.ToGRPC(unavailable("秒杀服务不可用"))
	}
	reply, err := s.svc.GetBuyerReservation(ctx, in.GetActivityId(), in.GetTenantId())
	if err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	return reply, nil
}

func (s *grpcServer) GetVoucher(ctx context.Context, in *mallv1.VoucherReq) (*mallv1.VoucherReply, error) {
	if s.svc == nil {
		return nil, mallerr.ToGRPC(unavailable("秒杀服务不可用"))
	}
	reply, err := s.svc.GetVoucher(ctx, in.GetVoucher(), in.GetTenantId())
	if err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	return reply, nil
}
