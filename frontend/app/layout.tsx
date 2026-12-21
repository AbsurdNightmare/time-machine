import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "Time Machine",
  description: "查看 Agent 的每一步执行，从任意一步重做。",
};

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode;
}>) {
  return (
    <html lang="zh-CN" className="h-full antialiased">
      <body className="min-h-full flex flex-col">{children}</body>
    </html>
  );
}
