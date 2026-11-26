"use strict";

class OrbitXPCMCapture extends AudioWorkletProcessor {
  constructor() {
    super();
    this.packetFrames = 960;
    this.samples = new Float32Array(this.packetFrames);
    this.offset = 0;
    this.packetStart = 0;
    this.playbackQueue = [];
    this.playbackQueuedFrames = 0;
    this.playbackOffset = 0;
    this.playbackActive = false;
    this.port.onmessage = ({ data }) => {
      if (data?.type !== "playback" || !(data.samples instanceof Float32Array)) return;
      while (this.playbackQueue.length && this.playbackQueuedFrames + data.samples.length > sampleRate / 2) {
        const dropped = this.playbackQueue.shift();
        const remaining = dropped.length - this.playbackOffset;
        this.playbackQueuedFrames -= remaining;
        this.playbackOffset = 0;
      }
      this.playbackQueue.push(data.samples);
      this.playbackQueuedFrames += data.samples.length;
    };
  }

  process(inputs, outputs) {
    const input = inputs[0];
    for (const channel of outputs[0] || []) channel.fill(0);

    if (input?.length) {
      const frames = input[0].length;
      for (let frame = 0; frame < frames; frame += 1) {
        if (this.offset === 0) this.packetStart = currentFrame + frame;
        let sample = 0;
        for (const channel of input) sample += channel[frame] || 0;
        this.samples[this.offset] = sample / input.length;
        this.offset += 1;
        if (this.offset === this.packetFrames) {
          const samples = this.samples;
          this.port.postMessage({
            type: "capture",
            samples,
            timestamp: Math.round(this.packetStart * 1_000_000 / sampleRate),
          }, [samples.buffer]);
          this.samples = new Float32Array(this.packetFrames);
          this.offset = 0;
        }
      }
    }

    const output = outputs[0] || [];
    if (!this.playbackActive && this.playbackQueuedFrames >= sampleRate * 0.06) {
      this.playbackActive = true;
    }
    if (this.playbackActive && output.length) {
      const frames = output[0].length;
      let written = 0;
      while (written < frames && this.playbackQueue.length) {
        const current = this.playbackQueue[0];
        const count = Math.min(frames - written, current.length - this.playbackOffset);
        const samples = current.subarray(this.playbackOffset, this.playbackOffset + count);
        for (const channel of output) channel.set(samples, written);
        written += count;
        this.playbackOffset += count;
        this.playbackQueuedFrames -= count;
        if (this.playbackOffset === current.length) {
          this.playbackQueue.shift();
          this.playbackOffset = 0;
        }
      }
      if (!this.playbackQueue.length) this.playbackActive = false;
    }
    return true;
  }
}

registerProcessor("orbitx-pcm-capture", OrbitXPCMCapture);
