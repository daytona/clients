from daytona import (
    CreateSandboxFromSnapshotParams,
    Daytona,
    DaytonaTimeoutError,
    ExecutionError,
    OutputMessage,
    Resources,
    Sandbox,
)


def main():
    daytona = Daytona()

    # sbx1 = daytona.get('s1')
    # print(f"sbx1 autoDestroyAt: {sbx1.auto_destroy_at}")

    # sbx2 = daytona.get('s5')
    # print(f"sbx2 autoDestroyAt: {sbx2.auto_destroy_at}")

    # sbx2.set_ttl(1)

    sbx = daytona.create(CreateSandboxFromSnapshotParams(ttl_minutes=0))
    print(f"sbx autoDestroyAt: {sbx.auto_destroy_at}")

if __name__ == "__main__":
    main()
