# Homebrew formula template — packaging/release.sh fills in version and sha256 values.
# Put the filled file in a tap (e.g. bluekidds/homebrew-tap/Formula/tade.rb): brew install bluekidds/tap/tade
class Tade < Formula
  desc "Tiny tmux-native multi-agent ADE: one Go binary, many AI coding agents at a glance"
  homepage "https://github.com/bluekidds/tade"
  version "__VERSION__"
  license "Apache-2.0"

  depends_on "tmux"

  on_macos do
    on_arm do
      url "https://github.com/bluekidds/tade/releases/download/v#{version}/tade-#{version}-darwin-arm64.tar.gz"
      sha256 "__SHA_DARWIN_ARM64__"
    end
    on_intel do
      url "https://github.com/bluekidds/tade/releases/download/v#{version}/tade-#{version}-darwin-amd64.tar.gz"
      sha256 "__SHA_DARWIN_AMD64__"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/bluekidds/tade/releases/download/v#{version}/tade-#{version}-linux-arm64.tar.gz"
      sha256 "__SHA_LINUX_ARM64__"
    end
    on_intel do
      url "https://github.com/bluekidds/tade/releases/download/v#{version}/tade-#{version}-linux-amd64.tar.gz"
      sha256 "__SHA_LINUX_AMD64__"
    end
  end

  def install
    bin.install Dir["tade-darwin-*", "tade-linux-*"].first => "tade"
    bin.install Dir["tade-net-*"].first => "tade-net"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/tade version")
    assert_match "tmux", shell_output("#{bin}/tade doctor", 0..1)
  end
end
