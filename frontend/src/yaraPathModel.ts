import type { components } from "./schema";

type PathEdge = components["schemas"]["PathEdge"];
type PathChoice = components["schemas"]["PathChoice"];

export function chooseYaraEdge(path: PathEdge[], choice: PathChoice) {
  return [
    ...path,
    { edge_id: choice.edge_id, instance_path: choice.instance_path },
  ];
}

export function yaraSourceFile(text: string) {
  return new Blob([text], {
    type: "text/plain;charset=utf-8",
    endings: "transparent",
  });
}
