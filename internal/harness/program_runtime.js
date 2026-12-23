// The replayable TypeScript workflow runtime of run_typescript, verbatim from mistralai-vibe-harness 0.1.35
// (Apache-2.0, mistralai/vibe/harness/core/_native.abi3.so). program_engine.go fills the __NAME__ placeholders
// and runs one round of a program with it; program_scheduler.go replays the rounds.
"use strict";

(async function () {
  const __previous = __PREVIOUS_OPERATIONS__;
  const __input = __INPUT__;
  const __toolBindings = __TOOL_BINDINGS__;
  const __executionId = __EXECUTION_ID__;
  const __round = __ROUND__;
  const __originalCode = __ORIGINAL_CODE__;
  const __timeUnixMs = __TIME_UNIX_MS__;
  const __randomSeed = __RANDOM_SEED__;
  const __maxProgramEffects = __MAX_PROGRAM_EFFECTS__;
  const __maxProgramOperations = __MAX_PROGRAM_OPERATIONS__;
  const __budgetError = __BUDGET_ERROR__;
  const __stopAtBudget = globalThis.__harnessStopAtBudget;
  delete globalThis.__harnessStopAtBudget;
  const __output = [];
  const __stdout = [];
  const __stdoutPositions = [];
  const __stderr = [];
  let __index = 0;
  let __replayed = 0;
  const __lastRoundStart = __firstOperationOfLastRound();
  let __diverged = false;
  let __stepDepth = 0;
  let __stepRandomState = 0;
  let __externalEffectCount = 0;
  let __pendingBatchClosing = false;
  let __pendingBatchClosed = false;
  const __OriginalPromise = Promise;
  const __OriginalPromiseResolve = Promise.resolve.bind(Promise);
  const __OriginalPromiseReject = Promise.reject.bind(Promise);
  const __OriginalPromiseThen = Promise.prototype.then;
  const __OriginalJSONParse = JSON.parse.bind(JSON);
  const __OriginalJSONStringify = JSON.stringify.bind(JSON);
  const __OriginalArrayIsArray = Array.isArray.bind(Array);
  const __OriginalObjectCreate = Object.create.bind(Object);
  const __OriginalObjectKeys = Object.keys.bind(Object);
  const __OriginalObjectSetPrototypeOf = Object.setPrototypeOf.bind(Object);
  const __OriginalTypeError = TypeError;
  const __someOutput = Array.prototype.some.bind(__output);
  const __joinStdout = Array.prototype.join.bind(__stdout);
  const __joinStderr = Array.prototype.join.bind(__stderr);
  let __resolvePendingToolBarrier = () => {};
  const __pendingToolBarrier = new __OriginalPromise((resolve) => {
    __resolvePendingToolBarrier = resolve;
  });

  function __serialize(value) {
    if (value === undefined) return null;
    return __OriginalJSONParse(__OriginalJSONStringify(value));
  }

  function __serializeError(error) {
    try {
      if (error instanceof ToolError) {
        return __serialize({
          name: error.name,
          message: error.message,
          stack: error.stack,
          code: error.code,
          tool: error.tool,
          details: error.details,
          structuredContent: error.structuredContent,
        });
      }
      if (error instanceof Error) {
        return __serialize({ name: error.name, message: error.message, stack: error.stack });
      }
      return __serialize(error);
    } catch (_) {
      try {
        return { name: "Error", message: String(error) };
      } catch (_) {
        return { name: "Error", message: "unserializable error" };
      }
    }
  }

  function __copyJSONDataWithoutHooks(value, ancestors) {
    if (value === null || typeof value === "string" || typeof value === "boolean") return value;
    if (typeof value === "number") {
      return value === value && value !== Infinity && value !== -Infinity ? value : null;
    }
    if (typeof value === "bigint") {
      throw new __OriginalTypeError("BigInt values cannot be serialized to JSON");
    }
    if (typeof value !== "object") return undefined;

    for (let index = 0; index < ancestors.length; index += 1) {
      if (ancestors[index] === value) {
        throw new __OriginalTypeError("Converting circular structure to JSON");
      }
    }
    ancestors[ancestors.length] = value;

    let copy;
    if (__OriginalArrayIsArray(value)) {
      copy = [];
      __OriginalObjectSetPrototypeOf(copy, null);
      for (let index = 0; index < value.length; index += 1) {
        const item = __copyJSONDataWithoutHooks(value[index], ancestors);
        copy[index] = item === undefined ? null : item;
      }
    } else {
      copy = __OriginalObjectCreate(null);
      const keys = __OriginalObjectKeys(value);
      for (let index = 0; index < keys.length; index += 1) {
        const key = keys[index];
        const item = __copyJSONDataWithoutHooks(value[key], ancestors);
        if (item !== undefined) copy[key] = item;
      }
    }

    ancestors.length -= 1;
    return copy;
  }

  function __serializeEvaluatorResult(value) {
    const ancestors = [];
    __OriginalObjectSetPrototypeOf(ancestors, null);
    return __OriginalJSONStringify(__copyJSONDataWithoutHooks(value, ancestors));
  }

  // For each console.log line, the number of operations recorded before it.
  function __logPositions() {
    const recordedBefore = [];
    let count = 0;
    for (let index = 0; index <= __output.length; index += 1) {
      recordedBefore[index] = count;
      if (index < __output.length && __output[index]) count += 1;
    }
    const positions = [];
    __OriginalObjectSetPrototypeOf(positions, null);
    for (let index = 0; index < __stdoutPositions.length; index += 1) {
      positions[index] = recordedBefore[__stdoutPositions[index]];
    }
    return positions;
  }

  function __recordedOperations() {
    const operations = [];
    __OriginalObjectSetPrototypeOf(operations, null);
    for (let index = 0; index < __output.length; index += 1) {
      if (__output[index]) operations[operations.length] = __output[index];
    }
    return operations;
  }

  function __deserializeError(error) {
    if (error && typeof error === "object" && typeof error.message === "string") {
      const replayed = error.name === "ToolError" && typeof error.code === "string"
        ? new ToolError(error.message, {
            code: error.code,
            tool: error.tool,
            details: error.details,
            structuredContent: error.structuredContent,
          })
        : new Error(error.message, { cause: error });
      replayed.name = typeof error.name === "string" ? error.name : "Error";
      if (typeof error.stack === "string") replayed.stack = error.stack;
      return replayed;
    }
    return error;
  }

  // Every failed tool call rejects with a ToolError: `message` is readable,
  // `code` is the stable error code, and `tool` names the called function.
  // All fields are enumerable, so a returned or logged ToolError keeps them.
  class ToolError extends Error {
    constructor(message, options) {
      super(message);
      Object.defineProperty(this, "message", {
        value: message,
        writable: true,
        configurable: true,
        enumerable: true,
      });
      this.name = "ToolError";
      this.code = options.code;
      this.tool = options.tool;
      if (options.details !== undefined && options.details !== null) this.details = options.details;
      if (options.structuredContent !== undefined) this.structuredContent = options.structuredContent;
    }
  }
  Object.defineProperty(globalThis, "ToolError", {
    value: ToolError,
    writable: true,
    configurable: true,
    enumerable: false,
  });

  // A recorded rejection stores the error code in `name`. A checkpoint from
  // before ToolError may hold a raw argument validation report without a
  // `message`; replay rejects with it unchanged, as the program first saw it.
  function __toolError(rejection, tool) {
    if (rejection && typeof rejection === "object" && rejection.type === "jsonSchemaArgumentValidationError"
      && typeof rejection.message !== "string") {
      return rejection;
    }
    const record = rejection && typeof rejection === "object" ? rejection : {};
    const code = typeof record.name === "string" ? record.name : "tool_error";
    let message = record.message;
    if (typeof message !== "string") {
      let serialized;
      try {
        serialized = __OriginalJSONStringify(rejection);
      } catch (_) {
        serialized = String(rejection);
      }
      message = tool + " failed: " + serialized;
    }
    return new ToolError(message, {
      code,
      tool,
      details: record.details,
      structuredContent: record.structuredContent,
    });
  }

  function __canonical(value) {
    if (Array.isArray(value)) return value.map(__canonical);
    if (value && typeof value === "object") {
      const result = {};
      for (const key of Object.keys(value).sort()) result[key] = __canonical(value[key]);
      return result;
    }
    return value;
  }

  function __equal(left, right) {
    return __OriginalJSONStringify(__canonical(left)) === __OriginalJSONStringify(__canonical(right));
  }

  function __normalizeArgs(args) {
    if (args === undefined || args === null) return {};
    return __serialize(args);
  }

  function __lookup(name, args) {
    const current = __previous[__index];
    if (!current) return { type: "new" };
    if (current.type === "pending_tool") return { type: "mismatch" };
    if (current.function.name === name && __equal(current.function.arguments ?? {}, args)) {
      return { type: "replay", state: current };
    }
    return { type: "mismatch" };
  }

  function __operationId(kind, index) {
    return __executionId + ":" + kind + ":" + String(index);
  }

  function __operationExecutionId(id) {
    return id.slice(0, id.lastIndexOf(":", id.lastIndexOf(":") - 1));
  }

  // Index of the first operation recorded by the previous round, or -1 before
  // the first round. A round replays a prefix of the recorded operations and
  // records new ones after it, so the operations of the previous round are the
  // trailing ones that share its execution id. While some of them are still
  // pending, this evaluation only reads what the program printed and sends
  // nothing, so it also returns -1.
  function __firstOperationOfLastRound() {
    if (__previous.length === 0) return -1;
    if (__previous.some((operation) => operation.type === "pending_tool")) return -1;
    const last = __operationExecutionId(__previous[__previous.length - 1].id);
    let start = __previous.length - 1;
    while (start > 0 && __operationExecutionId(__previous[start - 1].id) === last) start -= 1;
    return start;
  }

  function __internalRace(left, right) {
    return new __OriginalPromise((resolve, reject) => {
      __OriginalPromiseThen.call(left, resolve, reject);
      __OriginalPromiseThen.call(right, resolve, reject);
    });
  }

  function __consumeExternalEffectBudget() {
    if (__externalEffectCount >= __maxProgramEffects) __throwEffectBudgetExceeded();
    __externalEffectCount += 1;
  }

  // Replay restarts the per-round counters. Every earlier round sent at least
  // one new operation, so the round number also counts toward the effect limit
  // when this round sends one. A program that replays its recorded operations
  // has already counted at least that many effects in this round, so this only
  // stops a program that keeps sending operations it does not replay.
  // __checkReplayProgress normally stops such a program first.
  function __consumeNewExternalEffectBudget() {
    if (__round >= __maxProgramEffects) __throwEffectBudgetExceeded();
    __consumeExternalEffectBudget();
  }

  function __throwEffectBudgetExceeded() {
    throw new Error("run_typescript exceeded maxProgramEffects (" + String(__maxProgramEffects) + ").");
  }

  function __checkProgramOperationBudget() {
    if (__index >= __maxProgramOperations) {
      __checkTimeBudget();
      throw new Error("run_typescript exceeded maxProgramOperations (" + String(__maxProgramOperations) + ").");
    }
  }

  // After the time budget, Core stops the program before its next tool call.
  // A fresh step stops it here, so a program cannot keep running on steps.
  function __checkTimeBudget() {
    if (__budgetError === null) return;
    __stopProgram(__budgetError);
  }

  // Ends the program with `error`. Unlike a thrown error, the program cannot
  // catch this stop.
  function __stopProgram(error) {
    __stopAtBudget({
      type: "code_result",
      stdout: __stdout.length > 0 ? __joinStdout("\n") : undefined,
      stderr: __stderr.length > 0 ? __joinStderr("\n") : undefined,
      tool_state: __recordedOperations(),
      log_positions: __logPositions(),
      result: { type: "error", error },
    });
  }

  // A round that sends new operations must first replay the first operation
  // that the previous round sent. Otherwise it sends that operation again, and
  // the next round does the same.
  function __checkReplayProgress() {
    if (__replayed > __lastRoundStart) return;
    __stopProgram({
      name: "ProgramReplayDiverged",
      message: "run_typescript stopped: its last tool calls already ran, but when the program " +
        "ran again with their results, it took a different path before it used them. Core " +
        "stopped it so it does not send those calls again. Check their effects before you " +
        "repeat them.",
    });
  }

  function __callTool(name, displayName, argsInput) {
    if (__stepDepth > 0) {
      return __OriginalPromiseReject(new Error(
        "Tool calls are not allowed inside step(). Call tools before or after step()."));
    }
    let args;
    try {
      args = __normalizeArgs(argsInput);
    } catch (error) {
      return __OriginalPromiseReject(error);
    }
    __checkProgramOperationBudget();

    // A call rejected above never reads replay state, so every round rejects it
    // the same way. From here on, a call either replays the recorded operation
    // at its index or records a new one at that index.
    if (!__diverged) {
      const lookup = __lookup(name, args);
      if (lookup.type === "replay") {
        __consumeExternalEffectBudget();
        __output.push(lookup.state);
        __index += 1;
        __replayed += 1;
        if (lookup.state.type === "resolved_tool") return __OriginalPromiseResolve(lookup.state.result);
        return __OriginalPromiseReject(__toolError(lookup.state.error, displayName));
      }
      if (lookup.type === "mismatch") __diverged = true;
    }

    // Keep a pending batch to operations reached before the scheduled close.
    // Later microtask branches are speculative until replay has real results.
    if (__pendingBatchClosed) {
      __consumeExternalEffectBudget();
      return new __OriginalPromise(() => {});
    }

    __checkReplayProgress();
    const operationIndex = __index;
    __consumeNewExternalEffectBudget();
    __index += 1;
    __output.push({
      kind: "external",
      type: "pending_tool",
      id: __operationId("tool", operationIndex),
      function: { name, arguments: args },
    });
    if (!__pendingBatchClosing) {
      __pendingBatchClosing = true;
      __OriginalPromiseThen.call(__OriginalPromiseResolve(), () => {
        __pendingBatchClosed = true;
        __resolvePendingToolBarrier();
      });
    }
    return new __OriginalPromise(() => {});
  }

  function __beginStep(suspendAfterPending) {
    const args = {};
    const name = "__internal__.step";
    __checkProgramOperationBudget();
    if (suspendAfterPending && __output.some((operation) => operation && operation.type === "pending_tool")) {
      return { type: "suspend" };
    }

    if (!__diverged) {
      const lookup = __lookup(name, args);
      if (lookup.type === "replay") {
        __output.push(lookup.state);
        __index += 1;
        __replayed += 1;
        if (lookup.state.type === "resolved_tool") return { type: "resolve", value: lookup.state.result };
        return { type: "reject", value: lookup.state.error };
      }
      if (lookup.type === "mismatch") __diverged = true;
    }

    __checkTimeBudget();
    const operationIndex = __index;
    const outputIndex = __output.length;
    __index += 1;
    __output.push(null);
    __stepRandomState = __mixStepSeed(__randomSeed, operationIndex);
    return { type: "run", operationIndex, outputIndex };
  }

  function __finishStep(instruction, result) {
    const args = {};
    __output[instruction.outputIndex] = result.type === "success"
      ? {
          kind: "internal",
          type: "resolved_tool",
          id: __operationId("step", instruction.operationIndex),
          function: { name: "__internal__.step", arguments: args },
          result: result.value,
        }
      : {
          kind: "internal",
          type: "rejected_tool",
          id: __operationId("step", instruction.operationIndex),
          function: { name: "__internal__.step", arguments: args },
          error: result.error,
        };
  }

  async function step(callback) {
    if (typeof callback !== "function") throw new Error("step() expects a function.");
    if (__stepDepth > 0) throw new Error("Nested step() calls are not supported.");
    const instruction = __beginStep(true);
    if (instruction.type === "resolve") return instruction.value;
    if (instruction.type === "reject") throw __deserializeError(instruction.value);
    if (instruction.type === "suspend") return await new __OriginalPromise(() => {});

    __stepDepth += 1;
    try {
      const value = __serialize(await callback());
      __finishStep(instruction, { type: "success", value });
      return value;
    } catch (error) {
      __finishStep(instruction, { type: "error", error: __serializeError(error) });
      throw error;
    } finally {
      __stepDepth -= 1;
    }
  }

  const console = Object.freeze({
    log: (...args) => {
      __stdoutPositions[__stdoutPositions.length] = __output.length;
      __stdout.push(args.map((value) => {
        if (typeof value === "string") return value;
        try { return __OriginalJSONStringify(value); } catch (_) { return String(value); }
      }).join(" "));
    },
    info: (...args) => console.log(...args),
    debug: (...args) => console.log(...args),
    error: (...args) => __stderr.push(args.map((value) => {
      if (typeof value === "string") return value;
      try { return __OriginalJSONStringify(value); } catch (_) { return String(value); }
    }).join(" ")),
    warn: (...args) => console.error(...args),
  });

  const tools = {};
  for (const binding of __toolBindings) {
    const namespace = binding.namespace;
    const functionName = binding.function_name;
    if (!tools[namespace]) tools[namespace] = {};
    const displayName = "tools." + namespace + "." + functionName;
    tools[namespace][functionName] = (args) => __callTool(binding.runtime_name, displayName, args);
  }
  for (const namespace of Object.keys(tools)) Object.freeze(tools[namespace]);
  Object.freeze(tools);

  const __OriginalDate = Date;
  const __OriginalPromiseRace = Promise.race.bind(Promise);
  const __OriginalPromiseAny = Promise.any.bind(Promise);
  // Let contenders settle without a global step scope so their tools and ambient
  // operations remain independent. Only the selected outcome is recorded here.
  function __recordPromiseSelectionOutcome(outcome) {
    const instruction = __beginStep(false);
    if (instruction.type === "resolve") return instruction.value;
    if (instruction.type === "reject") throw __deserializeError(instruction.value);

    const recorded = __serialize(outcome);
    __finishStep(instruction, { type: "success", value: recorded });
    return recorded;
  }
  async function __durablePromiseRace(values) {
    const entries = [];
    for (const value of values) {
      const entry = __OriginalPromiseResolve(value);
      entries.push(entry);
    }
    return await new __OriginalPromise((resolve, reject) => {
      let selected = false;
      const select = (observedWinnerIndex) => {
        if (selected) return;
        selected = true;
        try {
          const winnerIndex = __recordPromiseSelectionOutcome(observedWinnerIndex);
          __OriginalPromiseThen.call(entries[winnerIndex], resolve, reject);
        } catch (error) {
          reject(error);
        }
      };
      for (let index = 0; index < entries.length; index += 1) {
        __OriginalPromiseThen.call(entries[index], () => select(index), () => select(index));
      }
    });
  }
  async function __durablePromiseAny(values) {
    const entries = [];
    for (const value of values) {
      const entry = __OriginalPromiseResolve(value);
      entries.push(entry);
    }
    if (entries.length === 0) {
      __recordPromiseSelectionOutcome({ type: "all_rejected" });
      return await __OriginalPromiseAny(entries);
    }
    return await new __OriginalPromise((resolve, reject) => {
      let rejectedCount = 0;
      let selected = false;
      const select = (observedOutcome) => {
        if (selected) return;
        selected = true;
        try {
          const outcome = __recordPromiseSelectionOutcome(observedOutcome);
          const selectedEntry = outcome.type === "all_rejected"
            ? __OriginalPromiseAny(entries)
            : entries[outcome.index];
          __OriginalPromiseThen.call(selectedEntry, resolve, reject);
        } catch (error) {
          reject(error);
        }
      };
      for (let index = 0; index < entries.length; index += 1) {
        __OriginalPromiseThen.call(
          entries[index],
          () => select({ type: "fulfilled", index }),
          () => {
            rejectedCount += 1;
            if (rejectedCount === entries.length) select({ type: "all_rejected" });
          },
        );
      }
    });
  }
  function __mixStepSeed(seed, operationIndex) {
    let value = (seed ^ Math.imul((operationIndex + 1) >>> 0, 0x9e3779b9)) >>> 0;
    value ^= value >>> 16;
    value = Math.imul(value, 0x7feb352d) >>> 0;
    value ^= value >>> 15;
    value = Math.imul(value, 0x846ca68b) >>> 0;
    value ^= value >>> 16;
    return value === 0 ? 0x6d2b79f5 : value;
  }
  function __nextStepRandom() {
    __stepRandomState ^= __stepRandomState << 13;
    __stepRandomState ^= __stepRandomState >>> 17;
    __stepRandomState ^= __stepRandomState << 5;
    __stepRandomState >>>= 0;
    return __stepRandomState / 4294967296;
  }
  function __runDurableSync(callback) {
    if (__stepDepth > 0) return callback();
    // Synchronous durable builtins cannot leave a partial step, so they may record after pending tools.
    const instruction = __beginStep(false);
    if (instruction.type === "resolve") return instruction.value;
    if (instruction.type === "reject") throw __deserializeError(instruction.value);

    __stepDepth += 1;
    try {
      const value = __serialize(callback());
      __finishStep(instruction, { type: "success", value });
      return value;
    } catch (error) {
      __finishStep(instruction, { type: "error", error: __serializeError(error) });
      throw error;
    } finally {
      __stepDepth -= 1;
    }
  }
  function __durableNow() {
    return __runDurableSync(function () { return __timeUnixMs; });
  }
  Date = function Date(...args) {
    if (new.target === undefined) {
      return new __OriginalDate(__durableNow()).toString();
    }
    if (args.length === 0) {
      return Reflect.construct(__OriginalDate, [__durableNow()]);
    }
    return Reflect.construct(__OriginalDate, args);
  };
  Date.now = function () { return __durableNow(); };
  Date.parse = __OriginalDate.parse.bind(__OriginalDate);
  Date.UTC = __OriginalDate.UTC.bind(__OriginalDate);
  Date.prototype = __OriginalDate.prototype;
  Math.random = function () {
    return __runDurableSync(function () {
      return __nextStepRandom();
    });
  };
  globalThis.crypto = Object.freeze({
    randomUUID: function () {
      return __runDurableSync(function () {
        return "xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx".replace(/[xy]/g, (character) => {
          const value = Math.floor(__nextStepRandom() * 16);
          return (character === "x" ? value : (value & 3) | 8).toString(16);
        });
      });
    },
    getRandomValues: function (array) {
      if (!ArrayBuffer.isView(array) || array instanceof DataView || typeof array.length !== "number") {
        throw new TypeError("crypto.getRandomValues() expects an integer typed array.");
      }
      const randomBytes = __runDurableSync(function () {
        const values = [];
        for (let index = 0; index < array.byteLength; index += 1) {
          values.push(Math.floor(__nextStepRandom() * 256));
        }
        return values;
      });
      const bytes = new Uint8Array(array.buffer, array.byteOffset, array.byteLength);
      for (let index = 0; index < bytes.length; index += 1) {
        bytes[index] = randomBytes[index];
      }
      return array;
    },
  });
  globalThis.performance = Object.freeze({
    now: function () {
      return __runDurableSync(function () { return __timeUnixMs; });
    },
  });
  Promise.race = function (values) {
    // An explicit step already records the complete selection result.
    if (__stepDepth > 0) return __OriginalPromiseRace(values);
    return __durablePromiseRace(values);
  };
  Promise.any = function (values) {
    // An explicit step already records the complete selection result.
    if (__stepDepth > 0) return __OriginalPromiseAny(values);
    return __durablePromiseAny(values);
  };
  globalThis.fetch = function () { throw new Error("fetch() is not supported in the sandbox. Use a tool to make HTTP requests instead."); };
  globalThis.setTimeout = function (callback, delay, ...args) {
    if (delay !== undefined && delay !== 0) {
      throw new Error("Only zero-delay setTimeout() is supported in this sandbox.");
    }
    Promise.resolve().then(function () { callback(...args); });
    return 0;
  };
  globalThis.setInterval = function () { throw new Error("setInterval() is not supported in the sandbox. It introduces non-deterministic timing."); };
  globalThis.setImmediate = function (callback, ...args) {
    Promise.resolve().then(function () { callback(...args); });
    return 0;
  };
  globalThis.clearTimeout = function () {};
  globalThis.clearInterval = function () { throw new Error("clearInterval() is not supported in the sandbox because timers are disabled."); };
  globalThis.clearImmediate = function () {};
  globalThis.eval = function () { throw new Error("eval() is not supported in the sandbox. Write your logic directly in the main function instead."); };
  // V8 reserves resizable and growable buffers outside the ArrayBuffer
  // allocator, so the memory budget cannot bound them. Each buffer constructor
  // is replaced by a proxy that refuses `maxByteLength` and forwards only the
  // length. The proxy is installed as both the global and
  // `prototype.constructor`, so user code never receives the original
  // constructor. The handler has no prototype and the trap uses captured
  // builtins, so user code that patches `Object.prototype` or `Reflect` cannot
  // observe the proxy target.
  const __reflectConstruct = Reflect.construct;
  const __TypeError = TypeError;
  function __withoutMaxByteLength(original, name) {
    const guarded = new Proxy(original, {
      __proto__: null,
      construct(target, args, newTarget) {
        const options = args[1];
        if (Object(options) === options && options.maxByteLength !== undefined) {
          throw new __TypeError(`${name} maxByteLength is not supported in the sandbox.`);
        }
        return __reflectConstruct(target, [args[0]], newTarget);
      },
    });
    Object.defineProperty(original.prototype, "constructor", {
      value: guarded,
      writable: true,
      enumerable: false,
      configurable: true,
    });
    return guarded;
  }
  Object.defineProperty(globalThis, "ArrayBuffer", {
    value: __withoutMaxByteLength(ArrayBuffer, "ArrayBuffer"),
    writable: true,
    enumerable: false,
    configurable: true,
  });
  if (typeof SharedArrayBuffer === "function") {
    __withoutMaxByteLength(SharedArrayBuffer, "SharedArrayBuffer");
    delete globalThis.SharedArrayBuffer;
  }

  const __userProgram = __USER_PROGRAM__;
  const __AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
  const __runUserCode = new __AsyncFunction(
    "tools",
    "step",
    "input",
    "console",
    `"use strict";\n${__userProgram}\n` +
      `if (typeof main !== "function") throw new Error("run_typescript code must define async function main().");\n` +
      `return await main(input);`,
  );
  let __collected;
  try {
    const __value = await __internalRace(
      __runUserCode(tools, step, __input, console),
      __pendingToolBarrier,
    );
    __collected = {
      type: "success",
      value: __serialize(__value),
    };
  } catch (error) {
    __collected = { type: "error", error: __serializeError(error) };
  }

  const __stdoutText = __stdout.length > 0 ? __joinStdout("\n") : undefined;
  const __stderrText = __stderr.length > 0 ? __joinStderr("\n") : undefined;
  const __hasPending = __someOutput((operation) => operation && operation.type === "pending_tool");
  const __result = __hasPending
    ? {
        type: "partial_evaluation",
        partial_evaluation: { code: __originalCode, input: __input, tool_state: __recordedOperations() },
        logs: { stdout: __stdoutText, stderr: __stderrText, log_positions: __logPositions() },
      }
    : {
        type: "code_result",
        stdout: __stdoutText,
        stderr: __stderrText,
        tool_state: __recordedOperations(),
        log_positions: __logPositions(),
        result: __collected,
      };
  return __serializeEvaluatorResult(__result);
})();
