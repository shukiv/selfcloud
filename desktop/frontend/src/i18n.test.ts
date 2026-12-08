import { describe, expect, it } from "vitest";
import { dictionaries } from "./i18n";

describe("desktop translations",()=>{
  it("provides every English label in all seven locales",()=>{
    const keys=Object.keys(dictionaries.en).sort();
    expect(Object.keys(dictionaries)).toEqual(["ar","en","es","fr","he","pt","ru"]);
    for(const [locale,words] of Object.entries(dictionaries)) expect(Object.keys(words).sort(),locale).toEqual(keys);
  });
});
