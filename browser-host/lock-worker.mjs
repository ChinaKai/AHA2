import {once} from "node:events";
import {createProfileLocks} from "./lock.mjs";

const [root, profileID] = process.argv.slice(2);
const locks = createProfileLocks(root);
const release = once(process, "disconnect");
let lock;
try {
  lock = await locks.acquire(profileID);
  process.send("ACQUIRED");
} catch (error) {
  process.send(error.code || "UNKNOWN");
}
// Never release on a timer. A slow second worker must still see a live holder.
await release;
await locks.release(lock);
