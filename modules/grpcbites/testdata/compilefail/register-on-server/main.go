// A gRPC service is registered on the Registrar of srv.Public() or srv.Require(policy), never on
// the Server itself, so a service that states neither does not compile (ADR 0121, as ADR 0102 for
// routes); Require takes at least one Policy.
package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/grpcbites"
	"google.golang.org/grpc/health"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
)

func main() {
	app := bites.New()
	srv := grpcbites.New(app, grpcbites.Options{Addr: ":9090"})
	healthgrpc.RegisterHealthServer(srv, health.NewServer())                // ERROR "grpcbites.Server does not implement grpc.ServiceRegistrar .missing method RegisterService."
	srv.RegisterService(&healthgrpc.Health_ServiceDesc, health.NewServer()) // ERROR "srv.RegisterService undefined"
	srv.Require()                                                           // ERROR "not enough arguments in call to srv.Require"
}
