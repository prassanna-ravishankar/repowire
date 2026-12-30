import Policy, { policyMetadata } from "@/components/policy/Policy";

export const metadata = policyMetadata("privacy");

export default function Page() {
  return <Policy page="privacy" />;
}
