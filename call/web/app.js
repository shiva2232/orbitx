"use strict";

const setupView = document.querySelector("#setup");
const sessionView = document.querySelector("#session");
const roleButtons = [...document.querySelectorAll(".role-option")];
const setupHint = document.querySelector("#setup-hint");
const startButton = document.querySelector("#start-button");
const setupError = document.querySelector("#setup-error");
const connectionPill = document.querySelector("#connection-pill");
const connectionLabel = document.querySelector("#connection-label");
const callButton = document.querySelector("#call-button");
const hangupButton = document.querySelector("#hangup-button");
const incomingCall = document.querySelector("#incoming-call");
const acceptCallButton = document.querySelector("#accept-call");
const declineCallButton = document.querySelector("#decline-call");
const callLabel = document.querySelector("#call-label");
const remoteCanvas = document.querySelector("#remote-canvas");
const localVideo = document.querySelector("#local-video");
const remotePlaceholder = document.querySelector("#remote-placeholder");
const localPlaceholder = document.querySelector("#local-placeholder");
const chatForm = document.querySelector("#chat-form");
const chatInput = document.querySelector("#chat-input");
const chatMessages = document.querySelector("#chat-messages");
const chatEmpty = document.querySelector("#chat-empty");
const toast = document.querySelector("#toast");

let role = "A";
let ownUID = "";
let deviceIdentity;
let socket;
let peerConnected = false;
let peerUID = "";
let localStream;
let toastTimer;
let callActive = false;
let callGeneration = 0;
let mediaRevision = 0;
let mediaPipelineGeneration = 0;
let mediaPipelinePromise;
let mediaRecoveryPromise;
let mediaPipelineReady = false;
let mediaSendActive = false;
let peerMediaReady = false;
let audioContext;
let audioWorkletLoaded = false;
let audioSource;
let audioCaptureNode;
let audioEncoder;
let audioDecoder;
let videoEncoder;
let videoDecoder;
let videoCaptureCanvas;
let videoCaptureContext;
let videoFrameRequest;
let videoFrameNumber = 0;
let lastVideoFrameTime = 0;
let forceVideoKeyFrame = true;
let waitForVideoKeyFrame = true;
let remoteCanvasContext;

function setRole(nextRole) {
  role = nextRole;
  for (const button of roleButtons) {
    const selected = button.dataset.role === role;
    button.classList.toggle("selected", selected);
    button.setAttribute("aria-pressed", String(selected));
  }
  if (role === "A") {
    setupHint.textContent = "Connect as A. First-time devices pair with the oldest waiting B.";
    document.querySelector("#start-label").textContent = "Connect as A";
  } else {
    setupHint.textContent = "Connect as B. First-time devices pair with the oldest waiting A.";
    document.querySelector("#start-label").textContent = "Connect as B";
  }
  setupError.hidden = true;
}

roleButtons.forEach((button) => button.addEventListener("click", () => setRole(button.dataset.role)));
setRole(role);

startButton.addEventListener("click", startSession);

async function startSession() {
  setupError.hidden = true;
  startButton.disabled = true;
  document.querySelector("#start-label").textContent = "Connecting...";
  try {
    deviceIdentity = await getDeviceIdentity();
    ownUID = await fingerprint(deviceIdentity.publicKey);
    setupView.hidden = true;
    sessionView.hidden = false;
    document.querySelector("#session-heading").textContent = `Peer ${role} session`;
    document.querySelector("#peer-uid-label").textContent = `Pinned device UID: ${ownUID}`;
    connectSocket(deviceIdentity);
  } catch (error) {
    setupError.textContent = error.message || "Could not start the session. Please try again.";
    setupError.hidden = false;
    startButton.disabled = false;
    document.querySelector("#start-label").textContent = `Connect as ${role}`;
  }
}

function openIdentityDatabase() {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open("orbitx-call-device", 1);
    request.onupgradeneeded = () => request.result.createObjectStore("identity");
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(new Error("Could not open browser device-key storage."));
  });
}

function identityRequest(database, mode, action) {
  return new Promise((resolve, reject) => {
    const transaction = database.transaction("identity", mode);
    const request = action(transaction.objectStore("identity"));
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(new Error("Could not access browser device-key storage."));
    transaction.onabort = () => reject(new Error("Browser device-key storage transaction failed."));
  });
}

async function getDeviceIdentity() {
  if (!globalThis.crypto?.subtle || !globalThis.indexedDB) {
    throw new Error("This browser does not support secure persistent device keys.");
  }
  const database = await openIdentityDatabase();
  let identity = await identityRequest(database, "readonly", (store) => store.get("device"));
  if (!identity) {
    const keyPair = await crypto.subtle.generateKey(
      { name: "ECDSA", namedCurve: "P-256" },
      false,
      ["sign", "verify"],
    );
    const publicKey = await crypto.subtle.exportKey("spki", keyPair.publicKey);
    identity = { privateKey: keyPair.privateKey, publicKey };
    await identityRequest(database, "readwrite", (store) => store.put(identity, "device"));
  }
  database.close();
  return { privateKey: identity.privateKey, publicKey: new Uint8Array(identity.publicKey) };
}

async function fingerprint(publicKey) {
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", publicKey));
  return [...digest].map((byte) => byte.toString(16).padStart(2, "0")).join("");
}

function bytesToBase64(value) {
  const bytes = value instanceof Uint8Array ? value : new Uint8Array(value);
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary);
}

function base64ToBytes(value) {
  return Uint8Array.from(atob(value), (character) => character.charCodeAt(0));
}

function connectSocket(identity) {
  setConnection("Connecting securely", false);
  const scheme = location.protocol === "https:" ? "wss:" : "ws:";
  const query = new URLSearchParams({ role, key: bytesToBase64(identity.publicKey) });
  socket = new WebSocket(`${scheme}//${location.host}/ws?${query}`);
  socket.binaryType = "arraybuffer";
  socket.addEventListener("open", () => {
    callLabel.textContent = "Waiting for your peer";
  });
  socket.addEventListener("message", (event) => {
    if (typeof event.data !== "string") {
      receiveMediaFrame(event.data);
      return;
    }
    let message;
    try {
      message = JSON.parse(event.data);
    } catch {
      return;
    }
    handleMessage(message);
  });
  socket.addEventListener("close", (event) => {
    peerConnected = false;
    peerUID = "";
    updatePeerUI();
    setConnection(event.code === 1008 ? "Pairing unavailable" : "Session disconnected", false);
    if (event.code === 1008) showToast(event.reason || "Could not authenticate or pair this device.");
  });
  socket.addEventListener("error", () => showToast("The secure connection failed. Check the server certificate and try again."));
}

function handleMessage(message) {
  const payload = message.payload || {};
  switch (message.type) {
    case "auth-challenge":
      answerChallenge(payload.nonce).catch((error) => {
        showToast(error.message || "Device authentication failed.");
        socket?.close(1008, "Device authentication failed");
      });
      break;
    case "auth-error":
      showToast(payload.message || "Device authentication failed.");
      break;
    case "pair-waiting":
      setConnection("Waiting for the opposite role", false);
      callLabel.textContent = "Your device is pinned; waiting for its peer";
      break;
    case "pair-ready":
      showToast("Your pinned peer has been paired automatically.");
      break;
    case "room-ready":
      setConnection("Waiting for your peer", false);
      break;
    case "peer-status":
      peerConnected = Boolean(payload.connected);
      peerUID = payload.uid || "";
      updatePeerUI();
      if (peerConnected) {
        setConnection("Peer connected securely", true);
        showToast("Your peer has joined the room.");
      } else if (payload.uid) {
        setConnection("Peer disconnected", false);
        showToast("Your peer left the session.");
        if (callActive) finishCall(false);
      } else {
        setConnection("Waiting for your peer", false);
      }
      break;
    case "chat":
      if (typeof payload.text === "string" && payload.text.length <= 2000) {
        addMessage(payload.text, false);
        showToast("New message from your peer.");
      }
      break;
    case "call-request":
      if (!callActive) {
        incomingCall.hidden = false;
        callLabel.textContent = "Incoming call";
        showToast("Incoming call from your peer.");
      }
      break;
    case "call-accept":
      startMediaPipelines(callGeneration).catch((error) => {
        if (!callActive) return;
        send("call-end");
        finishCall(false);
        showMediaError(error);
      });
      break;
    case "call-reject":
      finishCall(false);
      incomingCall.hidden = true;
      callLabel.textContent = "Your peer declined the call";
      showToast("Your peer declined the call.");
      break;
    case "media-ready":
      if (Number.isSafeInteger(payload.revision) && payload.revision === mediaRevision) {
        peerMediaReady = true;
        if (mediaPipelineReady) startMediaSending();
      }
      break;
    case "media-reset":
      if (Number.isSafeInteger(payload.revision) && payload.revision > mediaRevision) {
        mediaRevision = payload.revision;
        recoverMediaPipelines("Your peer is restoring the media pipeline.", false);
      }
      break;
    case "call-end":
      finishCall(false);
      showToast("The call ended.");
      break;
  }
}

async function answerChallenge(nonce) {
  if (!deviceIdentity || typeof nonce !== "string") throw new Error("The server sent an invalid device challenge.");
  const signature = await crypto.subtle.sign(
    { name: "ECDSA", hash: "SHA-256" },
    deviceIdentity.privateKey,
    base64ToBytes(nonce),
  );
  if (!send("authenticate", { signature: bytesToBase64(signature) })) {
    throw new Error("Could not authenticate this browser session.");
  }
}

function setConnection(label, connected) {
  connectionLabel.textContent = label;
  connectionPill.classList.toggle("offline", !connected);
}

function updatePeerUI() {
  document.querySelector("#chat-status").textContent = peerConnected ? "Peer online" : "Waiting for peer";
  document.querySelector("#chat-status").classList.toggle("online", peerConnected);
  document.querySelector("#peer-uid-label").textContent = peerConnected
    ? `Your UID: ${ownUID} · Peer UID: ${peerUID}`
    : `Pinned device UID: ${ownUID}`;
  chatInput.disabled = !peerConnected;
  document.querySelector("#send-button").disabled = !peerConnected;
  callButton.disabled = !peerConnected || callActive;
  if (peerConnected) document.querySelector("#remote-label").textContent = "Peer connected";
}

function send(type, payload = {}) {
  if (socket?.readyState !== WebSocket.OPEN) return false;
  socket.send(JSON.stringify({ type, payload }));
  return true;
}

chatForm.addEventListener("submit", (event) => {
  event.preventDefault();
  const text = chatInput.value.trim();
  if (!text || !peerConnected || !send("chat", { text })) return;
  addMessage(text, true);
  chatInput.value = "";
});

function addMessage(text, mine) {
  chatEmpty.hidden = true;
  const item = document.createElement("article");
  item.className = `message${mine ? " mine" : ""}`;
  const meta = document.createElement("div");
  meta.className = "message-meta";
  meta.textContent = `${mine ? "You" : "Peer"} · ${new Intl.DateTimeFormat([], { hour: "numeric", minute: "2-digit" }).format(new Date())}`;
  const body = document.createElement("div");
  body.className = "message-body";
  body.textContent = text;
  item.append(meta, body);
  chatMessages.append(item);
  chatMessages.scrollTop = chatMessages.scrollHeight;
}

callButton.addEventListener("click", async () => {
  try {
    await prepareCall();
    callGeneration += 1;
    mediaRevision = 0;
    callActive = true;
    updatePeerUI();
    setCallControls(true);
    callLabel.textContent = "Calling your peer...";
    if (!send("call-request")) throw new Error("The secure session is not connected.");
  } catch (error) {
    finishCall(false);
    showMediaError(error);
  }
});

acceptCallButton.addEventListener("click", async () => {
  try {
    await prepareCall();
    callGeneration += 1;
    mediaRevision = 0;
    incomingCall.hidden = true;
    callActive = true;
    updatePeerUI();
    setCallControls(true);
    callLabel.textContent = "Connecting call...";
    if (!send("call-accept")) throw new Error("The secure session is not connected.");
    await startMediaPipelines(callGeneration);
  } catch (error) {
    send("call-reject");
    finishCall(false);
    showMediaError(error);
  }
});

declineCallButton.addEventListener("click", () => {
  send("call-reject");
  incomingCall.hidden = true;
  callLabel.textContent = "Call declined";
});
hangupButton.addEventListener("click", () => finishCall(true));

async function prepareCall() {
  if (!navigator.mediaDevices?.getUserMedia) {
    throw new Error("Camera and microphone require a trusted HTTPS page. Open this site using the trusted certificate.");
  }
  if (!audioContext) {
    audioContext = new AudioContext({ sampleRate: 48_000 });
    watchAudioContext(audioContext);
  }
  if (audioContext.sampleRate !== 48_000) {
    throw new Error("The browser could not create the required 48 kHz audio context.");
  }
  await audioContext.resume();
  if (!localStream) {
    localStream = await navigator.mediaDevices.getUserMedia({
      audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      video: { width: { ideal: 640 }, height: { ideal: 360 }, frameRate: { ideal: 24, max: 30 } },
    });
    localVideo.srcObject = localStream;
    localVideo.classList.add("active");
    localPlaceholder.hidden = true;
  }
}

async function startMediaPipelines(expectedCallGeneration) {
  if (!callActive || expectedCallGeneration !== callGeneration || mediaPipelineReady) return;
  if (mediaPipelinePromise) return mediaPipelinePromise;
  const pipelineGeneration = mediaPipelineGeneration;
  const setup = initializeMediaPipelines(expectedCallGeneration, pipelineGeneration);
  mediaPipelinePromise = setup;
  try {
    await setup;
  } catch (error) {
    if (expectedCallGeneration === callGeneration && pipelineGeneration === mediaPipelineGeneration) throw error;
  } finally {
    if (mediaPipelinePromise === setup) mediaPipelinePromise = undefined;
  }
}

function isMediaPipelineCurrent(expectedCallGeneration, pipelineGeneration) {
  return callActive &&
    expectedCallGeneration === callGeneration &&
    pipelineGeneration === mediaPipelineGeneration;
}

function watchAudioContext(context) {
  context.addEventListener("statechange", () => {
    if (!callActive || audioContext !== context) return;
    if (context.state === "suspended") {
      context.resume().catch((error) => recoverMediaPipelines(error.message || "Audio playback was suspended."));
    } else if (context.state === "closed") {
      audioWorkletLoaded = false;
      recoverMediaPipelines("The audio context closed unexpectedly.");
    }
  });
}

async function initializeMediaPipelines(expectedCallGeneration, pipelineGeneration) {
  if (!globalThis.VideoEncoder || !globalThis.VideoDecoder ||
      !globalThis.AudioEncoder || !globalThis.AudioDecoder ||
      !globalThis.EncodedVideoChunk || !globalThis.EncodedAudioChunk) {
    throw new Error("This browser does not support real-time WebCodecs. Use current Chrome or Edge.");
  }
  const videoEncoderConfig = {
    codec: "vp8",
    width: 640,
    height: 360,
    bitrate: 400_000,
    framerate: 15,
    latencyMode: "realtime",
  };
  const videoDecoderConfig = {
    codec: "vp8",
    codedWidth: videoEncoderConfig.width,
    codedHeight: videoEncoderConfig.height,
  };
  const audioEncoderConfig = {
    codec: "opus",
    sampleRate: 48_000,
    numberOfChannels: 1,
    bitrate: 32_000,
  };
  const audioDecoderConfig = {
    codec: "opus",
    sampleRate: audioEncoderConfig.sampleRate,
    numberOfChannels: audioEncoderConfig.numberOfChannels,
  };
  const [supportedVideoEncoder, supportedVideoDecoder, supportedAudioEncoder, supportedAudioDecoder] = await Promise.all([
    VideoEncoder.isConfigSupported(videoEncoderConfig),
    VideoDecoder.isConfigSupported(videoDecoderConfig),
    AudioEncoder.isConfigSupported(audioEncoderConfig),
    AudioDecoder.isConfigSupported(audioDecoderConfig),
  ]);
  if (!isMediaPipelineCurrent(expectedCallGeneration, pipelineGeneration)) return;
  if (!supportedVideoEncoder.supported || !supportedVideoDecoder.supported ||
      !supportedAudioEncoder.supported || !supportedAudioDecoder.supported) {
    throw new Error("This browser does not provide the required VP8 video and Opus audio codecs.");
  }

  if (!audioContext || audioContext.state === "closed") {
    audioContext = new AudioContext({ sampleRate: audioEncoderConfig.sampleRate });
    audioWorkletLoaded = false;
    watchAudioContext(audioContext);
    await audioContext.resume();
    if (!isMediaPipelineCurrent(expectedCallGeneration, pipelineGeneration)) return;
  }
  if (audioContext.sampleRate !== audioEncoderConfig.sampleRate) throw new Error("Audio session sample rate changed.");
  const context = audioContext;
  if (!audioWorkletLoaded) {
    await context.audioWorklet.addModule("/audio-capture.js");
    if (!isMediaPipelineCurrent(expectedCallGeneration, pipelineGeneration)) return;
    audioWorkletLoaded = true;
  }
  remoteCanvasContext = remoteCanvas.getContext("2d", { alpha: false });
  if (!remoteCanvasContext) throw new Error("Could not initialize the remote video surface.");
  remoteCanvas.width = videoEncoderConfig.width;
  remoteCanvas.height = videoEncoderConfig.height;
  videoCaptureCanvas = document.createElement("canvas");
  videoCaptureCanvas.width = videoEncoderConfig.width;
  videoCaptureCanvas.height = videoEncoderConfig.height;
  videoCaptureContext = videoCaptureCanvas.getContext("2d", { alpha: false });
  if (!videoCaptureContext) throw new Error("Could not initialize video capture.");

  videoDecoder = new VideoDecoder({
    output: (frame) => drawRemoteVideo(frame, pipelineGeneration),
    error: (error) => handleMediaCodecError(error, pipelineGeneration),
  });
  videoDecoder.configure(videoDecoderConfig);
  audioDecoder = new AudioDecoder({
    output: (audioData) => playRemoteAudio(audioData, pipelineGeneration),
    error: (error) => handleMediaCodecError(error, pipelineGeneration),
  });
  audioDecoder.configure(audioDecoderConfig);
  videoEncoder = new VideoEncoder({
    output: (chunk) => sendVideoChunk(chunk, pipelineGeneration),
    error: (error) => handleMediaCodecError(error, pipelineGeneration),
  });
  videoEncoder.configure(videoEncoderConfig);
  audioEncoder = new AudioEncoder({
    output: (chunk) => sendAudioChunk(chunk, pipelineGeneration),
    error: (error) => handleMediaCodecError(error, pipelineGeneration),
  });
  audioEncoder.configure(audioEncoderConfig);

  audioSource = context.createMediaStreamSource(localStream);
  audioCaptureNode = new AudioWorkletNode(context, "orbitx-pcm-capture", {
    numberOfInputs: 1,
    numberOfOutputs: 1,
    outputChannelCount: [1],
  });
  audioCaptureNode.port.addEventListener("message", ({ data }) => {
    if (data?.type === "playback") return;
    if (data?.type !== "capture" ||
        !isMediaPipelineCurrent(expectedCallGeneration, pipelineGeneration) ||
        !mediaSendActive || !audioEncoder || audioEncoder.encodeQueueSize > 8) return;
    const samples = new Float32Array(data.samples);
    const audioData = new AudioData({
      format: "f32",
      sampleRate: context.sampleRate,
      numberOfFrames: samples.length,
      numberOfChannels: 1,
      timestamp: data.timestamp,
      data: samples,
    });
    try {
      audioEncoder.encode(audioData);
    } finally {
      audioData.close();
    }
  });
  audioCaptureNode.port.start();
  audioSource.connect(audioCaptureNode);
  audioCaptureNode.connect(context.destination);
  if (!isMediaPipelineCurrent(expectedCallGeneration, pipelineGeneration)) return;
  mediaPipelineReady = true;
  videoFrameNumber = 0;
  forceVideoKeyFrame = true;
  waitForVideoKeyFrame = true;
  if (!send("media-ready", { revision: mediaRevision })) throw new Error("Could not signal media readiness to your peer.");
  if (peerMediaReady) startMediaSending();
  callLabel.textContent = "Preparing compressed media...";
}

function startMediaSending() {
  if (mediaSendActive || !mediaPipelineReady || !peerMediaReady) return;
  mediaSendActive = true;
  lastVideoFrameTime = 0;
  captureVideoFrame();
  callLabel.textContent = "Sending compressed media through secure server...";
}

function captureVideoFrame() {
  if (!mediaSendActive || !videoEncoder) return;
  const now = performance.now();
  if (now - lastVideoFrameTime >= 1000 / 15 &&
      localVideo.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA &&
      videoEncoder.encodeQueueSize < 3) {
    videoCaptureContext.drawImage(localVideo, 0, 0, videoCaptureCanvas.width, videoCaptureCanvas.height);
    const timestamp = Math.round(now * 1000);
    const frame = new VideoFrame(videoCaptureCanvas, { timestamp });
    try {
      const keyFrame = forceVideoKeyFrame || videoFrameNumber % 45 === 0;
      videoEncoder.encode(frame, { keyFrame });
      forceVideoKeyFrame = false;
      videoFrameNumber += 1;
      lastVideoFrameTime = now;
    } finally {
      frame.close();
    }
  }
  videoFrameRequest = requestAnimationFrame(captureVideoFrame);
}

function sendVideoChunk(chunk, pipelineGeneration) {
  if (pipelineGeneration !== mediaPipelineGeneration) return;
  const payload = new Uint8Array(chunk.byteLength);
  chunk.copyTo(payload);
  if (!sendMediaFrame(1, chunk.type === "key" ? 1 : 0, chunk.timestamp, payload)) {
    forceVideoKeyFrame = true;
  }
}

function sendAudioChunk(chunk, pipelineGeneration) {
  if (pipelineGeneration !== mediaPipelineGeneration) return;
  const payload = new Uint8Array(chunk.byteLength);
  chunk.copyTo(payload);
  sendMediaFrame(2, 0, chunk.timestamp, payload);
}

function sendMediaFrame(type, flags, timestamp, payload) {
  if (!mediaSendActive || !callActive || socket?.readyState !== WebSocket.OPEN) return false;
  if (payload.byteLength + 10 > 512 * 1024) return false;
  if (socket.bufferedAmount > 512 * 1024) return false;
  const packet = new Uint8Array(10 + payload.byteLength);
  const header = new DataView(packet.buffer);
  header.setUint8(0, type);
  header.setUint8(1, flags);
  header.setBigUint64(2, BigInt(Math.max(0, Math.round(timestamp))), false);
  packet.set(payload, 10);
  socket.send(packet);
  return true;
}

function receiveMediaFrame(buffer) {
  if (!callActive || !mediaPipelineReady || !(buffer instanceof ArrayBuffer) || buffer.byteLength < 11) return;
  const header = new DataView(buffer);
  const type = header.getUint8(0);
  const flags = header.getUint8(1);
  const timestamp = Number(header.getBigUint64(2, false));
  const payload = new Uint8Array(buffer, 10);
  try {
    if (type === 1 && (flags & ~1) === 0) {
      if (videoDecoder?.state !== "configured") {
        recoverMediaPipelines("The video decoder closed unexpectedly.");
        return;
      }
      const keyFrame = Boolean(flags & 1);
      if (videoDecoder.decodeQueueSize > 6) {
        waitForVideoKeyFrame = true;
        return;
      }
      if (waitForVideoKeyFrame && !keyFrame) return;
      if (keyFrame) waitForVideoKeyFrame = false;
      videoDecoder.decode(new EncodedVideoChunk({
        type: keyFrame ? "key" : "delta",
        timestamp,
        data: payload,
      }));
    } else if (type === 2 && flags === 0) {
      if (audioDecoder?.state !== "configured") {
        recoverMediaPipelines("The audio decoder closed unexpectedly.");
        return;
      }
      if (audioDecoder.decodeQueueSize > 32) return;
      audioDecoder.decode(new EncodedAudioChunk({ type: "key", timestamp, data: payload }));
    }
  } catch (error) {
    if (/closed codec/i.test(error?.message || "") ||
        videoDecoder?.state !== "configured" || audioDecoder?.state !== "configured") {
      recoverMediaPipelines("A media codec closed during the call.");
    } else {
      showMediaError(error);
    }
  }
}

function drawRemoteVideo(frame, pipelineGeneration) {
  if (pipelineGeneration !== mediaPipelineGeneration || !mediaPipelineReady || !remoteCanvasContext) {
    frame.close();
    return;
  }
  try {
    remoteCanvasContext.drawImage(frame, 0, 0, remoteCanvas.width, remoteCanvas.height);
    remotePlaceholder.hidden = true;
  } finally {
    frame.close();
  }
}

function playRemoteAudio(audioData, pipelineGeneration) {
  if (pipelineGeneration !== mediaPipelineGeneration ||
      !mediaPipelineReady || !audioContext || audioContext.state === "closed" || !audioCaptureNode) {
    audioData.close();
    return;
  }
  try {
    const samples = new Float32Array(audioData.numberOfFrames);
    audioData.copyTo(samples, { planeIndex: 0, format: "f32-planar" });
    audioCaptureNode.port.postMessage({ type: "playback", samples }, [samples.buffer]);
  } finally {
    audioData.close();
  }
}

function handleMediaCodecError(error, pipelineGeneration) {
  if (pipelineGeneration !== mediaPipelineGeneration || !callActive) return;
  recoverMediaPipelines(error?.message || "A media codec failed.");
}

function recoverMediaPipelines(reason, notifyPeer = true) {
  if (!callActive || mediaRecoveryPromise) return mediaRecoveryPromise;
  const expectedCallGeneration = callGeneration;
  if (notifyPeer) {
    mediaRevision += 1;
    if (!send("media-reset", { revision: mediaRevision })) {
      showMediaError(new Error("The signaling connection was lost; media recovery will retry when the session is restored."));
      return;
    }
  }
  const recovery = (async () => {
    stopMediaPipelines(false);
    showToast(`${reason} Reconnecting media...`);
    let delay = 500;
    let attempt = 0;
    while (callActive && expectedCallGeneration === callGeneration) {
      try {
        await startMediaPipelines(expectedCallGeneration);
        if (!mediaPipelineReady) throw new Error("The media codecs did not become ready.");
        if (attempt > 0) showToast("Media connection restored.");
        return;
      } catch (error) {
        if (!callActive || expectedCallGeneration !== callGeneration) return;
        stopMediaPipelines(false);
        if (attempt === 0) showMediaError(new Error(`Automatically retrying media setup: ${error?.message || "codec initialization failed"}`));
        attempt += 1;
        await new Promise((resolve) => setTimeout(resolve, delay));
        delay = Math.min(delay * 2, 30_000);
      }
    }
  })();
  mediaRecoveryPromise = recovery;
  const clearRecovery = () => {
    if (mediaRecoveryPromise === recovery) mediaRecoveryPromise = undefined;
  };
  recovery.then(clearRecovery, clearRecovery);
  return recovery;
}

function stopMediaPipelines(closeAudioContext = true) {
  mediaPipelineGeneration += 1;
  mediaPipelineReady = false;
  mediaSendActive = false;
  peerMediaReady = false;
  mediaPipelinePromise = undefined;
  if (videoFrameRequest) cancelAnimationFrame(videoFrameRequest);
  videoFrameRequest = undefined;
  audioCaptureNode?.port.close();
  audioCaptureNode?.disconnect();
  audioSource?.disconnect();
  audioCaptureNode = undefined;
  audioSource = undefined;
  for (const encoder of [audioEncoder, videoEncoder, audioDecoder, videoDecoder]) {
    if (encoder && encoder.state !== "closed") encoder.close();
  }
  audioEncoder = undefined;
  videoEncoder = undefined;
  audioDecoder = undefined;
  videoDecoder = undefined;
  if (closeAudioContext && audioContext && audioContext.state !== "closed") {
    audioContext.close().catch(showMediaError);
  }
  if (closeAudioContext) {
    audioContext = undefined;
    audioWorkletLoaded = false;
  }
  remoteCanvasContext?.clearRect(0, 0, remoteCanvas.width, remoteCanvas.height);
}

function setCallControls(active) {
  hangupButton.hidden = !active;
  callButton.hidden = active;
  document.querySelector("#mute-button").disabled = !active;
  document.querySelector("#camera-button").disabled = !active;
}

function finishCall(notifyPeer) {
  if (notifyPeer) send("call-end");
  callGeneration += 1;
  mediaRevision = 0;
  mediaRecoveryPromise = undefined;
  callActive = false;
  incomingCall.hidden = true;
  stopMediaPipelines();
  if (localStream) {
    localStream.getTracks().forEach((track) => track.stop());
    localStream = null;
  }
  localVideo.srcObject = null;
  localVideo.classList.remove("active");
  localPlaceholder.hidden = false;
  remotePlaceholder.hidden = false;
  document.querySelector("#mute-button").classList.remove("is-off");
  document.querySelector("#camera-button").classList.remove("is-off");
  document.querySelector("#mute-button").setAttribute("aria-label", "Mute microphone");
  document.querySelector("#camera-button").setAttribute("aria-label", "Turn camera off");
  setCallControls(false);
  updatePeerUI();
  callLabel.textContent = peerConnected ? "Ready when you are" : "Waiting for your peer";
}

document.querySelector("#mute-button").addEventListener("click", (event) => {
  const track = localStream?.getAudioTracks()[0];
  if (!track) return;
  track.enabled = !track.enabled;
  const button = event.currentTarget;
  button.classList.toggle("is-off", !track.enabled);
  button.setAttribute("aria-label", track.enabled ? "Mute microphone" : "Unmute microphone");
  button.title = track.enabled ? "Mute microphone" : "Unmute microphone";
});

document.querySelector("#camera-button").addEventListener("click", (event) => {
  const track = localStream?.getVideoTracks()[0];
  if (!track) return;
  track.enabled = !track.enabled;
  const button = event.currentTarget;
  button.classList.toggle("is-off", !track.enabled);
  button.setAttribute("aria-label", track.enabled ? "Turn camera off" : "Turn camera on");
  button.title = track.enabled ? "Turn camera off" : "Turn camera on";
});

document.querySelector("#leave-button").addEventListener("click", () => {
  finishCall(true);
  socket?.close(1000, "Session left");
  sessionView.hidden = true;
  setupView.hidden = false;
  startButton.disabled = false;
  setRole("A");
});

let mediaErrorTimer;
function showMediaError(error) {
  const message = error?.name === "NotAllowedError"
    ? "Camera or microphone permission was denied. Allow access in your browser and try again."
    : error?.message || "Could not start the call. Check camera and microphone access.";
  const errorNode = document.querySelector("#media-error");
  errorNode.textContent = message;
  errorNode.hidden = false;
  clearTimeout(mediaErrorTimer);
  mediaErrorTimer = setTimeout(() => { errorNode.hidden = true; }, 8000);
}

function showToast(message) {
  toast.textContent = message;
  toast.classList.add("visible");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => toast.classList.remove("visible"), 3200);
}
