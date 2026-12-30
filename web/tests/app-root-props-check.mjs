import ts from "typescript";

// Require a literal type defined beside the component. Unknown compositions
// fail closed rather than silently missing fields from an intersection.
export function rootViewPropNames(source) {
  const file = ts.createSourceFile("AppRootView.tsx", source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  if (file.parseDiagnostics.length) throw new Error("AppRootView 源码无法解析");
  const type = file.statements.find((node) => ts.isTypeAliasDeclaration(node) && node.name.text === "AppRootViewProps");
  const component = file.statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === "AppRootView");
  const parameter = component?.parameters[0];
  if (!type || !ts.isTypeLiteralNode(type.type) || !parameter?.type || !ts.isTypeReferenceNode(parameter.type) || parameter.type.typeName.getText(file) !== "AppRootViewProps") {
    throw new Error("AppRootView 必须使用本文件直接声明的属性类型");
  }
  return type.type.members.map((member) => {
    if (!ts.isPropertySignature(member) || !member.name || !(ts.isIdentifier(member.name) || ts.isStringLiteral(member.name))) {
      throw new Error("AppRootView 属性必须为可明确识别的字段");
    }
    return member.name.text;
  }).sort();
}
