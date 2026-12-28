require 'net/http'
require 'openssl'
require 'socket'

# Checks the identity of the manager before sending it anything. Used by the
# wizard and the registration of all the sensors.
#
# The certificate has to be valid for the CAs of the system, or be the one of the
# given SHA-256 fingerprint, or be signed by the CA of that fingerprint.
module RbManagerTls
  class Error < StandardError; end

  PORT = 443
  TIMEOUT = 15
  CA_FILE = '/etc/nginx/ssl/redborder-ca.crt'.freeze
  CERT_FILE = '/etc/nginx/ssl/webui.crt'.freeze

  # Net::HTTP that only accepts the certificate of the fingerprint. The check is
  # after the handshake and before the request. The name of the certificate does
  # not matter, because the sensors usually connect to an IP address.
  class PinnedHTTP < Net::HTTP
    attr_accessor :fingerprint

    private

    def connect
      super
      return if RbManagerTls.pinned?(@socket.io.peer_cert, @socket.io.peer_cert_chain, fingerprint)

      @socket.close
      raise Error, "The certificate of the manager #{address} does not match the fingerprint #{RbManagerTls.pretty(fingerprint)}"
    end
  end

  module_function

  # HTTPS client for the manager
  def http(host, fingerprint = nil)
    pin = normalize(fingerprint)
    # The first argument of Net::HTTP.new is always the address of the server
    client = (pin ? PinnedHTTP : Net::HTTP).new(host, PORT)
    client.use_ssl = true
    client.open_timeout = TIMEOUT
    if pin
      client.verify_mode = OpenSSL::SSL::VERIFY_NONE # PinnedHTTP does it
      client.fingerprint = pin
    else
      client.verify_mode = OpenSSL::SSL::VERIFY_PEER
    end
    client
  end

  # Raises Error, with a message for the user, if the manager is not trusted
  def check!(host, fingerprint = nil)
    http(host, fingerprint).start { nil }
    true
  rescue OpenSSL::SSL::SSLError
    raise Error, untrusted_message(host)
  rescue SystemCallError, SocketError, IOError, Timeout::Error => e
    raise Error, "Cannot connect to the manager #{host}: #{e.message}"
  end

  # What the user has to compare: { fingerprint:, file: }. The file is the one of
  # the manager that has the same certificate.
  def identity(host)
    leaf, chain = peer_certs(host)
    ca = chain.find { |crt| crt.issuer == crt.subject && crt != leaf && signed_by?(leaf, chain, crt) }
    { fingerprint: digest(ca || leaf), file: ca ? CA_FILE : CERT_FILE }
  rescue OpenSSL::SSL::SSLError, SystemCallError, SocketError, IOError, Timeout::Error => e
    raise Error, "Cannot connect to the manager #{host}: #{e.message}"
  end

  def pinned?(leaf, chain, fingerprint)
    pin = normalize(fingerprint)
    return false if pin.nil? || leaf.nil?
    return Time.now.between?(leaf.not_before, leaf.not_after) if digest(leaf) == pin

    ca = (chain || []).find { |crt| digest(crt) == pin }
    !ca.nil? && signed_by?(leaf, chain, ca)
  end

  # 64 hexadecimal digits, or nil if it is empty
  def normalize(fingerprint)
    text = fingerprint.to_s.strip
    return if text.empty?

    hex = text.sub(/\A.*=/, '').delete(': ').downcase
    raise Error, "Invalid SHA-256 fingerprint of the manager: #{text}" unless hex.match?(/\A\h{64}\z/)

    hex
  end

  def pretty(fingerprint)
    normalize(fingerprint).upcase.scan(/../).join(':')
  end

  def command(file)
    "openssl x509 -in #{file} -noout -fingerprint -sha256"
  end

  # Asks the user of the wizard. Returns [trusted, fingerprint]; the fingerprint is
  # nil if the CAs of the system are enough
  def ask(host)
    begin
      check!(host)
      return [true, nil]
    rescue Error
      id = identity(host)
    end

    dialog = MRDialog.new
    dialog.clear = true
    dialog.dialog_options = '--defaultno'
    dialog.title = 'Identity of the manager'
    text = <<EOF

The certificate of #{host} is not signed by a public CA, so its identity has to be checked by hand.

SHA-256 fingerprint received:

#{pretty(id[:fingerprint]).scan(/.{1,48}/).join("\n")}

Compare it with the output of this command in the manager:

#{command(id[:file])}

If they are different, somebody can be impersonating the manager.

Are they the same?
EOF
    [dialog.yesno(text, 24, 76) ? true : false, id[:fingerprint]]
  rescue Error => e
    dialog = MRDialog.new
    dialog.clear = true
    dialog.title = 'ERROR connecting to the manager'
    dialog.msgbox("\n#{e.message.delete('`$"\\')}\n", 10, 60)
    [false, nil]
  end

  def untrusted_message(host)
    id = identity(host)
    <<EOF
The certificate of the manager #{host} is not signed by a public CA, or its name is not #{host}.
The SHA-256 fingerprint received is:
  #{pretty(id[:fingerprint])}
Compare it with the output of this command in the manager:
  #{command(id[:file])}
If they are the same, set it in /etc/redborder/rb_init_conf.yml and register again:
  manager_fingerprint: "#{id[:fingerprint]}"
EOF
  end

  def signed_by?(leaf, chain, ca)
    store = OpenSSL::X509::Store.new
    store.add_cert(ca)
    store.flags = OpenSSL::X509::V_FLAG_PARTIAL_CHAIN
    store.verify(leaf, chain)
  end

  def digest(crt)
    OpenSSL::Digest::SHA256.hexdigest(crt.to_der)
  end

  # Only to show the fingerprint: nothing is sent in this connection
  def peer_certs(host)
    context = OpenSSL::SSL::SSLContext.new
    context.verify_mode = OpenSSL::SSL::VERIFY_NONE
    tcp = Socket.tcp(host, PORT, connect_timeout: TIMEOUT)
    ssl = OpenSSL::SSL::SSLSocket.new(tcp, context)
    ssl.hostname = host unless host.match?(/\A[\d.]+\z/) || host.include?(':')
    Timeout.timeout(TIMEOUT) { ssl.connect }
    [ssl.peer_cert, ssl.peer_cert_chain || []]
  ensure
    ssl&.close
    tcp&.close
  end
end
