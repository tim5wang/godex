import { createServer } from "node:net";

// RFB 3.8 with security type None and a static 64×48 framebuffer.
export function desktopRfb(inputs: string[]) {
  return createServer((socket) => {
    socket.on("error", () => socket.destroy()); // status probes close immediately
    socket.write("RFB 003.008\n");
    const handshake = [
      { size: 12, reply: [1, 1] },
      { size: 1, reply: [0, 0, 0, 0] },
      { size: 1, reply: [0, 64, 0, 48, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0, 0, 0, 0, 1, 88] },
    ];
    let pending = Buffer.alloc(0);
    socket.on("data", (chunk) => {
      pending = Buffer.concat([pending, chunk]);
      while (pending.length) {
        const step = handshake[0];
        const size = step?.size ?? messageSize(pending);
        if (size < 0) return socket.destroy();
        if (!size || pending.length < size) return;
        const msg = pending.subarray(0, size);
        pending = pending.subarray(size);
        if (step) {
          socket.write(Buffer.from(step.reply));
          handshake.shift();
        } else if (msg[0] === 3 && msg[1] === 0) {
          const frame = Buffer.alloc(16 + 64 * 48 * 4);
          frame.set([0, 0, 0, 1, 0, 0, 0, 0, 0, 64, 0, 48]);
          frame.fill(127, 16);
          socket.write(frame);
        } else if (msg[0] === 4) {
          inputs.push(`key:${msg[1]}:${msg.readUInt32BE(4)}`);
        } else if (msg[0] === 5) {
          inputs.push(`pointer:${msg[1]}:${msg.readUInt16BE(2)}:${msg.readUInt16BE(4)}`);
        } else if (msg[0] === 6) {
          inputs.push("cut");
        }
      }
    });
  });
}

function messageSize(buf: Buffer) {
  switch (buf[0]) {
    case 0: return 20; // SetPixelFormat
    case 2: return buf.length < 4 ? 0 : 4 + 4 * buf.readUInt16BE(2);
    case 3: return 10;
    case 4: return 8;
    case 5: return 6;
    case 6: return buf.length < 8 ? 0 : 8 + buf.readUInt32BE(4);
    default: return -1;
  }
}
