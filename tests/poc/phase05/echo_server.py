import asyncio


async def echo(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    peer = writer.get_extra_info("peername")
    total = 0
    print(f"OPEN peer={peer}", flush=True)
    try:
        while data := await reader.read(65536):
            total += len(data)
            print(f"DATA peer={peer} bytes={len(data)} total={total}", flush=True)
            writer.write(data)
            await writer.drain()
    finally:
        print(f"CLOSE peer={peer} total={total}", flush=True)
        writer.close()
        await writer.wait_closed()


async def main() -> None:
    server = await asyncio.start_server(echo, "0.0.0.0", 9000)
    async with server:
        await server.serve_forever()


asyncio.run(main())
