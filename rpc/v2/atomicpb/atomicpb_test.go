package atomicpb_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/z5labs/atomic-go/rpc/v2/atomicpb"
)

// services lists every service in Atomic's contract revision 2, with the
// generated file that declares it and its generated client constructor.
var services = []struct {
	name      protoreflect.Name
	file      func() protoreflect.FileDescriptor
	newClient func(grpc.ClientConnInterface) any
}{
	{
		name: "AttestationService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_attestation_attestation_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewAttestationServiceClient(cc) },
	},
	{
		name: "DaemonService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_daemon_daemon_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewDaemonServiceClient(cc) },
	},
	{
		name: "GitInteropService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_git_interop_git_interop_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewGitInteropServiceClient(cc) },
	},
	{
		name: "KnowledgeService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_knowledge_knowledge_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewKnowledgeServiceClient(cc) },
	},
	{
		name: "MaintenanceService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_maintenance_maintenance_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewMaintenanceServiceClient(cc) },
	},
	{
		name: "ProvenanceService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_provenance_provenance_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewProvenanceServiceClient(cc) },
	},
	{
		name: "ReactorService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_reactor_reactor_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewReactorServiceClient(cc) },
	},
	{
		name: "RepositoryMutationService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_repository_mutation_repository_mutation_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewRepositoryMutationServiceClient(cc) },
	},
	{
		name: "RepositoryQueryService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_repository_query_repository_query_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewRepositoryQueryServiceClient(cc) },
	},
	{
		name: "SandboxService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_sandbox_sandbox_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewSandboxServiceClient(cc) },
	},
	{
		name: "SyncService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_sync_sync_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewSyncServiceClient(cc) },
	},
	{
		name: "TagService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_tag_tag_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewTagServiceClient(cc) },
	},
	{
		name: "TriageService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_triage_triage_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewTriageServiceClient(cc) },
	},
	{
		name: "VaultService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_vault_vault_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewVaultServiceClient(cc) },
	},
	{
		name: "ViewService",
		file: func() protoreflect.FileDescriptor {
			return atomicpb.File_atomic_services_view_view_service_proto
		},
		newClient: func(cc grpc.ClientConnInterface) any { return atomicpb.NewViewServiceClient(cc) },
	},
}

func TestServices(t *testing.T) {
	require.Len(t, services, 15)

	for _, svc := range services {
		t.Run(string(svc.name), func(t *testing.T) {
			t.Run("is declared in its generated file", func(t *testing.T) {
				sd := svc.file().Services().ByName(svc.name)
				require.NotNil(t, sd)
				require.Equal(t, protoreflect.FullName("atomic."+svc.name), sd.FullName())
				require.Positive(t, sd.Methods().Len())
			})

			t.Run("has a client constructed over a nil connection", func(t *testing.T) {
				// Constructing a client must not touch the connection, so a
				// nil one is enough; the client is never called.
				var cc grpc.ClientConnInterface
				require.NotNil(t, svc.newClient(cc))
			})
		})
	}
}

func TestServices_are_the_whole_contract(t *testing.T) {
	// Every service the generated descriptors register in package atomic
	// must be in the table above, and every one in the table must be
	// registered, so that a service Atomic adds or removes fails here.
	want := make(map[protoreflect.FullName]bool, len(services))
	for _, svc := range services {
		want[protoreflect.FullName("atomic."+svc.name)] = true
	}

	got := make(map[protoreflect.FullName]bool)
	protoregistry.GlobalFiles.RangeFilesByPackage("atomic", func(fd protoreflect.FileDescriptor) bool {
		sds := fd.Services()
		for i := range sds.Len() {
			got[sds.Get(i).FullName()] = true
		}
		return true
	})

	require.Equal(t, want, got)
}

func TestContractVersion(t *testing.T) {
	v := atomicpb.ContractVersion_CONTRACT_VERSION_2
	require.EqualValues(t, 2, v.Number())
	require.Equal(t, "CONTRACT_VERSION_2", v.String())

	vd := v.Descriptor().Values().ByNumber(v.Number())
	require.NotNil(t, vd)
	require.Equal(t, protoreflect.FullName("atomic.CONTRACT_VERSION_2"), vd.FullName())
	require.Equal(t, atomicpb.File_atomic_common_common_proto, vd.ParentFile())
}
