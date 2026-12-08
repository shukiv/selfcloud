import { describe, expect, it } from "vitest";
import { signInView, validateLetter, validateMountPath, validateServer } from "./validation";

describe("desktop form validation",()=>{
  it("allows https and loopback http only",()=>{expect(validateServer("https://cloud.example")).toBeUndefined();expect(validateServer("http://localhost:8080")).toBeUndefined();expect(validateServer("http://cloud.example")).toBeTruthy();expect(validateServer("https://user:pass@cloud.example")).toBeTruthy()});
  it("accepts the bracketed IPv6 loopback hostname",()=>{expect(validateServer("http://[::1]:8080")).toBeUndefined()});
  it("checks every drive letter boundary and uniqueness",()=>{for(const letter of "DEFGHIJKLMNOPQRSTUVWXYZ")expect(validateLetter(`${letter}:`,[])).toBeUndefined();expect(validateLetter("C:",[])).toBeTruthy();expect(validateLetter("R:",["r:"])).toBeTruthy()});
  it("checks absolute, clean, safe and non-overlapping folder paths",()=>{expect(validateMountPath("/srv/cloud","/home/u",[])).toBeUndefined();for(const path of ["relative","/","/home/u","/srv/../home","/srv/cloud"]){expect(validateMountPath(path,"/home/u",["/srv/cloud/nested"])).toBeTruthy()}});
  it("models the four sign-in states",()=>{expect(signInView(false,false,false)).toBe("server");expect(signInView(false,true,false)).toBe("waiting");expect(signInView(false,false,true)).toBe("failed");expect(signInView(true,false,false)).toBe("signed-in")});
});
